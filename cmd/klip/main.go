// Command klip receives clipboard content from your phone over the local
// network and puts it on this machine's clipboard.
//
// This file is the only place where the program is wired together: it builds
// the adapters and injects them into the use case. Nothing else in the
// codebase constructs another layer's dependencies.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/internal/clipboard/x11"
	"github.com/naheeju/klip-desktop/internal/config"
	"github.com/naheeju/klip-desktop/internal/discovery"
	"github.com/naheeju/klip-desktop/internal/notify"
	"github.com/naheeju/klip-desktop/internal/pairing"
	"github.com/naheeju/klip-desktop/internal/security"
	"github.com/naheeju/klip-desktop/internal/store"
	"github.com/naheeju/klip-desktop/internal/transport/ws"
)

// defaultListen is every interface: the phone has to reach us over the LAN.
// That is safe because all traffic is TLS and only paired devices get in.
const defaultListen = ":8787"

// errUsage means the command line was wrong and a message has already been
// printed, so main only needs to pick the exit code.
var errUsage = errors.New("usage error")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	// After the first signal starts a graceful shutdown, give the signals back
	// to the runtime: a second Ctrl+C then kills the process, instead of being
	// swallowed while a stuck connection holds the shutdown up.
	go func() {
		<-ctx.Done()
		stop()
	}()

	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()

	switch {
	case err == nil:
	case errors.Is(err, errUsage):
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "klip:", err)
		os.Exit(1)
	}
}

// run is main without the process-level parts (signals, os.Exit), so it can be
// tested.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// Plain "klip" (with or without flags) starts the daemon.
	if len(args) == 0 || (strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help") {
		return runDaemon(ctx, args, stdout, stderr)
	}

	switch args[0] {
	case "run":
		return runDaemon(ctx, args[1:], stdout, stderr)
	case "pair":
		return runPair(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		usage(stderr)
		return nil
	default:
		fmt.Fprintf(stderr, "klip: unknown command %q\n\n", args[0])
		usage(stderr)
		return errUsage
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: klip [command] [flags]

Commands:
  run     Receive clips (default). Shows a pairing QR code if no phone is paired
  pair    Pair a phone by showing a QR code

Run "klip run -h" for the flags of a command.
`)
}

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("klip run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", defaultListen, "address to listen on, as host:port")
	debug := fs.Bool("debug", false, "verbose logging (clip content is never logged)")
	pair := fs.Bool("pair", false, "show a pairing QR code even if a phone is already paired")
	host := fs.String("host", "", "laptop IP to put in the QR code (default: detected)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errUsage // the flag package has already printed the reason
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "klip run: unexpected argument %q\n", fs.Arg(0))
		return errUsage
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	// Plain text on stderr: that is what journald captures under systemd.
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	id, err := loadIdentity()
	if err != nil {
		return err
	}

	writer, err := x11.New(log)
	if err != nil {
		return fmt.Errorf("clipboard: %w", err)
	}
	defer writer.Close()

	// Notifications are a nicety. A machine without a session bus should still
	// receive clips, so failure here only downgrades the daemon. The variable
	// is declared as the interface type so that it stays a true nil when
	// unavailable: assigning a nil *notify.Notifier would make a non-nil
	// interface that panics on first use.
	var notifier clip.Notifier
	if n, err := notify.New(); err != nil {
		log.Warn("desktop notifications disabled", "err", err)
	} else {
		defer n.Close()
		notifier = n
	}

	svc := clip.NewService(writer, notifier, clip.NewDeduper(clip.DefaultDedupWindow), log)
	devices := store.New(id.dir)
	auth := pairing.NewService(devices, security.Secrets{})
	srv := ws.NewServer(svc, auth, log)

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listen, err)
	}

	paired, err := devices.HasDevices(ctx)
	if err != nil {
		ln.Close()
		return err
	}
	// The QR code carries the token, so it must never end up in the journal:
	// show it only when someone is at a terminal.
	if (*pair || !paired) && isTerminal(stdout) {
		token, err := security.NewOneTimeToken(tokenTTL)
		if err != nil {
			ln.Close()
			return err
		}
		if err := auth.StartPairing(token, func(_ context.Context, name string) bool {
			fmt.Fprintf(stdout, "\nPairing %q...\n", name)
			return true
		}); err != nil {
			ln.Close()
			return err
		}
		srv.OnPaired(func() { fmt.Fprintln(stdout, "Paired.") })
		if err := showPairingCode(stdout, ln, *host, id, token.Value()); err != nil {
			ln.Close()
			return err
		}
		expiry := time.AfterFunc(tokenTTL, func() {
			if !token.Used() {
				fmt.Fprintln(stdout, "The QR code expired. Restart with: klip --pair")
			}
		})
		defer expiry.Stop()
	} else if !paired {
		log.Warn("no phone paired yet: run klip in a terminal to pair")
	}

	// Discovery is a convenience: the phone also remembers the last address.
	if !isLoopback(ln.Addr()) {
		host, _ := os.Hostname()
		ad, err := discovery.Advertise("klip on "+host, port(ln), id.fingerprint)
		if err != nil {
			log.Warn("mDNS discovery disabled", "err", err)
		} else {
			defer ad.Close()
		}
	}

	go func() {
		if err := clip.Forward(ctx, writer, srv); err != nil {
			log.Warn("laptop to phone sync disabled", "err", err)
		}
	}()

	log.Info("klip is running", "listen", ln.Addr().String())
	return srv.Serve(ctx, id.secure(ln))
}

// isTerminal reports whether w is a character device, such as a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// identity is the laptop's TLS certificate and where it lives.
type identity struct {
	dir         string
	cert        tls.Certificate
	fingerprint string
}

func loadIdentity() (identity, error) {
	dir, err := config.Dir()
	if err != nil {
		return identity{}, err
	}
	cert, fp, err := security.LoadOrCreateCert(dir)
	if err != nil {
		return identity{}, err
	}
	return identity{dir: dir, cert: cert, fingerprint: fp}, nil
}

// secure wraps ln in TLS.
func (id identity) secure(ln net.Listener) net.Listener {
	return tls.NewListener(ln, &tls.Config{
		Certificates: []tls.Certificate{id.cert},
		MinVersion:   tls.VersionTLS13,
		NextProtos:   []string{"http/1.1"}, // WebSocket upgrade needs HTTP/1.1
	})
}

func port(ln net.Listener) int { return ln.Addr().(*net.TCPAddr).Port }

// isLoopback reports whether addr only accepts connections from this machine.
// A wildcard address such as 0.0.0.0 is not loopback.
func isLoopback(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP.IsLoopback()
}
