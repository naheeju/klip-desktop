package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/naheeju/klip-desktop/clip"
	"github.com/naheeju/klip-desktop/domain"
	"github.com/naheeju/klip-desktop/internal/pairing"
	"github.com/naheeju/klip-desktop/internal/pairing/qr"
	"github.com/naheeju/klip-desktop/internal/security"
	"github.com/naheeju/klip-desktop/internal/store"
	"github.com/naheeju/klip-desktop/internal/transport/ws"
)

const (
	tokenTTL       = 3 * time.Minute
	deliverTimeout = 10 * time.Second
)

var (
	errPaired  = errors.New("paired")
	errExpired = errors.New("the QR code expired, run klip pair again")
)

// runPair serves on the daemon's port just long enough to pair one device.
func runPair(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("klip pair", flag.ContinueOnError)
	fs.SetOutput(stderr)
	listen := fs.String("listen", defaultListen, "address to listen on; use the same as klip run")
	host := fs.String("host", "", "laptop IP to put in the QR code (default: detected)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "klip pair: unexpected argument %q\n", fs.Arg(0))
		return errUsage
	}

	id, err := loadIdentity()
	if err != nil {
		return err
	}
	token, err := security.NewOneTimeToken(tokenTTL)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", *listen)
	if errors.Is(err, syscall.EADDRINUSE) {
		return fmt.Errorf("%s is in use: stop Klip Desktop or the existing daemon first", *listen)
	}
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listen, err)
	}
	defer ln.Close()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	auth := pairing.NewService(store.New(id.dir), security.Secrets{})
	if err := auth.StartPairing(token, acceptor(cancel, stdout)); err != nil {
		return err
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	srv := ws.NewServer(notReady{}, auth, log)
	srv.OnPaired(func() { cancel(errPaired) })

	if err := showPairingCode(stdout, ln, *host, id, token.Value()); err != nil {
		return err
	}

	expiry := time.AfterFunc(tokenTTL, func() {
		if !token.Used() {
			cancel(errExpired)
		}
	})
	defer expiry.Stop()

	if err := srv.Serve(ctx, id.secure(ln)); err != nil {
		return err
	}
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errPaired):
		fmt.Fprintln(stdout, "Paired. Now start the daemon: klip")
		return nil
	case errors.Is(cause, context.Canceled):
		return nil // Ctrl+C
	default:
		return cause
	}
}

// acceptor pairs whoever presents the token, without asking. The one-time,
// short-lived token in the QR code is the proof that the phone saw this screen.
func acceptor(cancel context.CancelCauseFunc, stdout io.Writer) pairing.Confirm {
	return func(_ context.Context, name string) bool {
		fmt.Fprintf(stdout, "\nPairing %q...\n", name)
		// OnPaired normally ends pairing mode; this covers a lost reply.
		time.AfterFunc(deliverTimeout, func() {
			cancel(errors.New("could not send the secret to the phone, run klip pair again"))
		})
		return true
	}
}

// showPairingCode prints the QR code and link that pair a phone with ln.
func showPairingCode(w io.Writer, ln net.Listener, host string, id identity, token string) error {
	if host == "" {
		var err error
		if host, err = detectHost(ln.Addr()); err != nil {
			return fmt.Errorf("cannot detect this laptop's IP, pass --host: %w", err)
		}
	}
	name, _ := os.Hostname()
	link := "klip://pair?" + url.Values{
		"v":  {"1"},
		"h":  {host},
		"p":  {strconv.Itoa(port(ln))},
		"fp": {id.fingerprint},
		"t":  {token},
		"n":  {name},
	}.Encode()

	if err := qr.Print(w, link); err != nil {
		return err
	}
	// Printed to the terminal only, never logged: it carries the token.
	fmt.Fprintf(w, "\nScan it in the klip app, or paste this link:\n%s\n\nValid for %s. Ctrl+C to stop.\n", link, tokenTTL)
	return nil
}

// notReady refuses clips that arrive while pairing; the phone retries them
// against klip run.
type notReady struct{}

func (notReady) Receive(context.Context, domain.ClipItem) (clip.Outcome, error) {
	return 0, errors.New("pairing mode does not accept clips")
}

// detectHost picks the address the phone should connect to.
func detectHost(addr net.Addr) (string, error) {
	if ip := addr.(*net.TCPAddr).IP; !ip.IsUnspecified() {
		return ip.String(), nil
	}
	// Connecting a UDP socket sends nothing; it only asks the kernel which
	// local address the default route would use.
	conn, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
}
