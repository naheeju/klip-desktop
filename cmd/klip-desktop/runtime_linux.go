//go:build desktop && linux && cgo

package main

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/internal/clipboard/x11"
	"github.com/naheeju/klip-desktop/internal/config"
	"github.com/naheeju/klip-desktop/internal/desktop"
	"github.com/naheeju/klip-desktop/internal/discovery"
	"github.com/naheeju/klip-desktop/internal/notify"
	"github.com/naheeju/klip-desktop/internal/pairing"
	"github.com/naheeju/klip-desktop/internal/pairing/qr"
	"github.com/naheeju/klip-desktop/internal/security"
	"github.com/naheeju/klip-desktop/internal/store"
	"github.com/naheeju/klip-desktop/internal/transport/ws"
)

const desktopPairingTTL = 3 * time.Minute
const desktopListen = ":8787"

type activePairing struct {
	code  desktop.PairingCode
	timer *time.Timer
}

type desktopRuntime struct {
	ctx         context.Context
	cancel      context.CancelFunc
	log         *slog.Logger
	identity    desktopIdentity
	writer      *x11.Writer
	notifier    *notify.Notifier
	clips       *clip.Service
	devices     *store.File
	auth        *pairing.Service
	server      *ws.Server
	listener    net.Listener
	advert      io.Closer
	serveDone   chan struct{}
	forwardDone chan struct{}
	pairMu      sync.Mutex
	pairing     *activePairing
}

type desktopIdentity struct {
	dir         string
	cert        tls.Certificate
	fingerprint string
}

func newDesktopRuntime(parent context.Context, logger *slog.Logger) (*desktopRuntime, error) {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(parent)
	r := &desktopRuntime{ctx: ctx, cancel: cancel, log: logger}
	fail := func(err error) (*desktopRuntime, error) { r.Close(); return nil, err }

	dir, err := config.Dir()
	if err != nil {
		return fail(err)
	}
	cert, fingerprint, err := security.LoadOrCreateCert(dir)
	if err != nil {
		return fail(err)
	}
	r.identity = desktopIdentity{dir: dir, cert: cert, fingerprint: fingerprint}

	writer, err := x11.New(logger)
	if err != nil {
		return fail(fmt.Errorf("clipboard X11: %w", err))
	}
	r.writer = writer
	if n, notifyErr := notify.New(); notifyErr != nil {
		logger.Warn("notifikasi desktop tidak tersedia", "err", notifyErr)
	} else {
		r.notifier = n
	}

	r.clips = clip.NewService(writer, r.notifier, clip.NewDeduper(clip.DefaultDedupWindow), logger)
	r.clips.EnableHistory()
	r.devices = store.New(dir)
	r.auth = pairing.NewService(r.devices, security.Secrets{})
	r.server = ws.NewServer(r.clips, r.auth, logger)
	r.server.OnPaired(r.pairingCompleted)
	r.server.OnConnectionEvent(func(event ws.ConnectionEvent) {
		logger.Info("status perangkat berubah", "device", event.DeviceID, "connected", event.Connected)
	})

	listen := os.Getenv("KLIP_LISTEN")
	if listen == "" {
		listen = desktopListen
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fail(fmt.Errorf("listen on %s: %w", listen, err))
	}
	r.listener = ln

	if !isLoopback(ln.Addr()) {
		host, _ := os.Hostname()
		ad, discoverErr := discovery.Advertise("Klip on "+host, port(ln), fingerprint)
		if discoverErr != nil {
			logger.Warn("mDNS discovery tidak tersedia", "err", discoverErr)
		} else {
			r.advert = ad
		}
	}

	r.serveDone = make(chan struct{})
	r.forwardDone = make(chan struct{})
	go func() {
		defer close(r.serveDone)
		secureListener := tls.NewListener(ln, &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS13,
			NextProtos:   []string{"http/1.1"},
		})
		if err := r.server.Serve(ctx, secureListener); err != nil && ctx.Err() == nil {
			logger.Error("WebSocket server berhenti", "err", err)
		}
	}()
	go func() {
		defer close(r.forwardDone)
		if err := clip.ForwardWithHistory(ctx, writer, r.server, r.clips); err != nil && ctx.Err() == nil {
			logger.Warn("sinkronisasi laptop ke HP berhenti", "err", err)
		}
	}()
	return r, nil
}

func (r *desktopRuntime) Close() {
	if r == nil {
		return
	}
	_ = r.CancelPairing(context.Background())
	r.cancel()
	if r.listener != nil {
		_ = r.listener.Close()
	}
	if r.serveDone != nil {
		select {
		case <-r.serveDone:
		case <-time.After(6 * time.Second):
			r.log.Warn("timeout saat menghentikan WebSocket server")
		}
	}
	if r.forwardDone != nil {
		select {
		case <-r.forwardDone:
		case <-time.After(6 * time.Second):
			r.log.Warn("timeout saat menghentikan watcher clipboard")
		}
	}
	if r.advert != nil {
		_ = r.advert.Close()
	}
	if r.notifier != nil {
		_ = r.notifier.Close()
	}
	if r.writer != nil {
		_ = r.writer.Close()
	}
}

func (r *desktopRuntime) State(ctx context.Context) (desktop.State, error) {
	if err := ctx.Err(); err != nil {
		return desktop.State{}, err
	}
	devices, err := r.devices.List(ctx)
	if err != nil {
		return desktop.State{}, err
	}
	connections := make(map[string]ws.DeviceConnection)
	for _, c := range r.server.Connections() {
		connections[c.DeviceID] = c
	}
	result := desktop.State{
		Devices:   make([]desktop.Device, 0, len(devices)),
		Listening: r.listener != nil,
		Autostart: autostartEnabled(),
	}
	if r.listener != nil {
		result.Address = r.listener.Addr().String()
	}
	for _, d := range devices {
		view := desktop.Device{ID: d.ID, Name: d.Name, PairedAt: d.PairedAt}
		if c, ok := connections[d.ID]; ok {
			view.Connected, view.IP = true, c.IP
		}
		result.Devices = append(result.Devices, view)
	}
	r.pairMu.Lock()
	if r.pairing != nil && time.Now().Before(r.pairing.code.ExpiresAt) {
		code := r.pairing.code
		result.Pairing = &code
	}
	r.pairMu.Unlock()
	return result, nil
}

func (r *desktopRuntime) StartPairing(ctx context.Context) (desktop.PairingCode, error) {
	if err := ctx.Err(); err != nil {
		return desktop.PairingCode{}, err
	}
	r.pairMu.Lock()
	defer r.pairMu.Unlock()
	if r.pairing != nil && time.Now().Before(r.pairing.code.ExpiresAt) {
		return r.pairing.code, nil
	}
	if r.pairing != nil {
		r.stopPairingLocked()
	}
	token, err := security.NewOneTimeToken(desktopPairingTTL)
	if err != nil {
		return desktop.PairingCode{}, err
	}
	host, err := detectHost(r.listener.Addr())
	if err != nil {
		return desktop.PairingCode{}, fmt.Errorf("detect laptop IP: %w", err)
	}
	name, _ := os.Hostname()
	link := "klip://pair?" + url.Values{
		"v":  {"1"},
		"h":  {host},
		"p":  {strconv.Itoa(port(r.listener))},
		"fp": {r.identity.fingerprint},
		"t":  {token.Value()},
		"n":  {name},
	}.Encode()
	png, err := qr.PNG(link, 320)
	if err != nil {
		return desktop.PairingCode{}, err
	}
	code := desktop.PairingCode{
		ImageDataURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
		ExpiresAt:    time.Now().Add(desktopPairingTTL).UTC(),
	}
	if err := r.auth.StartPairing(token, func(_ context.Context, _ string) bool { return true }); err != nil {
		return desktop.PairingCode{}, err
	}
	entry := &activePairing{code: code}
	entry.timer = time.AfterFunc(desktopPairingTTL, func() { r.expirePairing(entry) })
	r.pairing = entry
	return code, nil
}

func (r *desktopRuntime) CancelPairing(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.pairMu.Lock()
	r.stopPairingLocked()
	r.pairMu.Unlock()
	return nil
}

func (r *desktopRuntime) pairingCompleted() {
	r.pairMu.Lock()
	r.stopPairingLocked()
	r.pairMu.Unlock()
}

func (r *desktopRuntime) expirePairing(entry *activePairing) {
	r.pairMu.Lock()
	defer r.pairMu.Unlock()
	if r.pairing == entry {
		r.stopPairingLocked()
	}
}

func (r *desktopRuntime) stopPairingLocked() {
	if r.pairing != nil && r.pairing.timer != nil {
		r.pairing.timer.Stop()
	}
	r.pairing = nil
	if r.auth != nil {
		r.auth.CancelPairing()
	}
}

func (r *desktopRuntime) ForgetDevice(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("device ID is required")
	}
	if err := r.devices.Delete(ctx, id); err != nil {
		return err
	}
	r.server.ForgetDevice(id)
	return nil
}

func (r *desktopRuntime) ListHistory(ctx context.Context, filter string) ([]desktop.HistoryEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch filter {
	case "", "text", "image":
	default:
		return nil, fmt.Errorf("unknown history filter %q", filter)
	}
	entries := r.clips.HistoryEntries(filter)
	out := make([]desktop.HistoryEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, desktop.HistoryEntry{
			ID: e.ID, Type: string(e.Type), MIME: e.MIME, Size: e.Size,
			Preview: e.Preview, Source: e.Source, CopiedAt: e.CopiedAt,
		})
	}
	return out, nil
}

func (r *desktopRuntime) HistoryContent(ctx context.Context, id string) (desktop.HistoryContent, error) {
	if err := ctx.Err(); err != nil {
		return desktop.HistoryContent{}, err
	}
	content, err := r.clips.HistoryContent(id)
	if err != nil {
		return desktop.HistoryContent{}, err
	}
	return desktop.HistoryContent{ID: content.ID, Text: content.Text, ImageDataURL: content.ImageDataURL}, nil
}

func (r *desktopRuntime) CopyHistory(ctx context.Context, id string) error {
	return r.clips.CopyHistory(ctx, id)
}

func (r *desktopRuntime) SetAutostart(ctx context.Context, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return configureAutostart(enabled)
}

func detectHost(addr net.Addr) (string, error) {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return "", fmt.Errorf("unexpected listener address %T", addr)
	}
	if !tcp.IP.IsUnspecified() {
		return tcp.IP.String(), nil
	}
	conn, err := net.DialTimeout("udp4", "192.0.2.1:9", time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	udp, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || udp.IP.IsUnspecified() {
		return "", errors.New("no active IPv4 route; connect to Wi-Fi first")
	}
	return udp.IP.String(), nil
}

func isLoopback(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}

func port(ln net.Listener) int { return ln.Addr().(*net.TCPAddr).Port }

func autostartPath() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "autostart", "klip-autostart.desktop"), nil
}

func autostartEnabled() bool {
	path, err := autostartPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

func configureAutostart(enabled bool) error {
	path, err := autostartPath()
	if err != nil {
		return err
	}
	if !enabled {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove autostart entry: %w", err)
		}
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate Klip executable: %w", err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create autostart directory: %w", err)
	}
	content := "[Desktop Entry]\nType=Application\nName=Klip\nComment=Sinkronisasi clipboard\nExec=" + desktopExecQuote(executable) + " --background\nTerminal=false\nX-GNOME-Autostart-enabled=true\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write autostart entry: %w", err)
	}
	return nil
}

func desktopExecQuote(value string) string {
	value = strings.ReplaceAll(value, "%", "%%")
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + value + `"`
}

// migrateLegacyAutostart disables only the exact legacy unit shipped by older
// Klip versions. It leaves unrelated systemd services and desktop entries alone.
func migrateLegacyAutostart(logger *slog.Logger) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return
	}
	unitPath := filepath.Join(configDir, "systemd", "user", "klip.service")
	data, err := os.ReadFile(unitPath)
	if err == nil && strings.Contains(string(data), "ExecStart=%h/.local/bin/klip run") {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "systemctl", "--user", "disable", "--now", "klip.service")
		out, runErr := cmd.CombinedOutput()
		cancel()
		if runErr != nil {
			logger.Warn("gagal menonaktifkan autostart daemon lama; pastikan tidak ada proses klip run yang memakai port 8787", "err", runErr, "output", strings.TrimSpace(string(out)))
		} else {
			_ = os.Remove(unitPath)
			ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
			_ = exec.CommandContext(ctx, "systemctl", "--user", "daemon-reload").Run()
			cancel()
			logger.Info("autostart systemd Klip lama dinonaktifkan")
		}
	}
	for _, name := range []string{"klip.desktop", "klip-autostart.desktop"} {
		legacyDesktop := filepath.Join(configDir, "autostart", name)
		if data, err := os.ReadFile(legacyDesktop); err == nil {
			content := string(data)
			if strings.Contains(content, "systemctl --user") && strings.Contains(content, "klip.service") {
				_ = os.Remove(legacyDesktop)
				logger.Info("entri autostart desktop Klip lama dihapus", "path", legacyDesktop)
			}
		}
	}
}

var _ desktop.Backend = (*desktopRuntime)(nil)
