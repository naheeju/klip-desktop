# klip

**Instant clipboard sync between your Android phone and your Linux laptop. No cloud, no accounts, no cables.**

Copy on one device, paste on the other. Take a screenshot on your phone, press `Ctrl+V` on your laptop.

`klip` is a small Go application for Linux that talks to the [Klip Android app](https://github.com/naheeju/klip) over your local network. The desktop app and headless CLI share the same protocol. Setup is a single QR scan.

> **Status:** early-stage but usable, tested on Linux Mint 22 / Cinnamon (amd64). Wayland and multiple devices aren't supported yet.

---

## Features

- **Scan once.** Pair with one QR code. The phone reconnects on its own.
- **Both directions.** Text and images copied on the phone land on the laptop clipboard, and the other way around.
- **Screenshots included.** New screenshots are sent without copying them first.
- **Clipboard history.** Recent clips from the phone and laptop can be filtered, previewed and copied again. The desktop keeps up to 50 entries in RAM, with a 48 MiB image budget.
- **Desktop app.** A Wails v3.1.0 window with QR pairing, paired-device status and removal, clipboard history, system-tray lifecycle and optional start-on-login.
- **Private by design.** LAN only, TLS 1.3 with certificate pinning, one-time pairing token. Clipboard content never touches a third-party server or disk.
- **Native Linux package.** A `.deb` installs the desktop app and the headless CLI; no Electron runtime is bundled.

## How it works

```
[Android phone]                                   [Linux laptop]
 klip app (Kotlin / Compose)                      Klip Desktop (Go + Wails)
  ├─ screenshot watcher ──┐                        ├─ QR pairing + device state
  ├─ copy detector ───────┼── WebSocket + TLS ───▶├─ clipboard history (RAM)
  └─ phone clipboard ◀────┘        (LAN)       ◀──└─ X11 clipboard watcher
                                                    │
                                                    └─ klip CLI (headless)
```

1. Klip Desktop shows a QR code, or `klip pair` shows one in a terminal.
2. You scan it with the Klip Android app.
3. The app pins the laptop's certificate, saves a device secret and reconnects automatically.

## Requirements

**Laptop**
- Linux on amd64 with X11 (tested on Linux Mint 22, Cinnamon); Wayland is not supported
- GTK4 and WebKitGTK 6.0 (the `.deb` pulls them in)

**Phone**
- Android 10 or newer, arm64
- The [Klip Android app](https://github.com/naheeju/klip) (its interface is in Indonesian)

Both need to be on the same network, without AP isolation.

## Install

1. **Laptop:** download the `.deb` from [Releases](../../releases/latest), then:

   ```bash
   sudo apt install ./klip_*_amd64.deb
   ```

   You get the desktop app (`klip-desktop`), the headless CLI (`klip`) and a menu entry.

2. **Phone:** download the APK from the [Android releases](https://github.com/naheeju/klip/releases/latest) and install it. Later updates show up as a card inside the app.

3. **Pair:** open **Klip** on the laptop, click **Sambungkan HP**, then tap **Scan kode QR** on the phone.

## Build from source

On Linux Mint 22 / Ubuntu 24.04:

```bash
sudo apt install build-essential pkg-config libgtk-4-dev libwebkitgtk-6.0-dev
```

Then (the Go version is pinned in `go.mod`):

```bash
git clone https://github.com/naheeju/klip-desktop.git
cd klip-desktop
make test
go test -tags "desktop production" ./...
make build
```

To make the `.deb`:

```bash
export PATH="$(go env GOPATH)/bin:$PATH"
make tools   # installs the pinned nfpm version
make deb     # writes it to dist/
```

## Usage

Open **Klip** from the application menu, or run `klip-desktop`. The first screen offers **Sambungkan HP** to show the pairing QR code. After pairing, the device reconnects automatically. Closing the window hides it to the system tray; use the tray menu to reopen or quit.

The CLI remains available for headless use:

```bash
klip run --debug  # start the daemon without the desktop window
klip pair         # show a one-time QR in the terminal, then exit
```

Both modes use port `8787` by default, so do not run the CLI daemon and Klip Desktop at the same time. Use `KLIP_LISTEN` to change the desktop listener address, or `klip run --listen <host:port>` for the CLI.

### Start on login

Turn on **Jalan pas login** in the desktop app. Klip writes one XDG autostart entry under `~/.config/autostart/`; it starts the desktop process in tray mode. The desktop app owns the daemon lifecycle, so the old `klip.service` systemd user unit is no longer used.

### Automatic copy sync

Screenshots work right after pairing. Sending text and images you copy on the phone needs extra permissions.

**Rooted (KernelSU, Magisk):** tap **Aktifin pakai root** in the app. KernelSU does not prompt, so first allow klip under Superuser in your root manager. The app then reads the log as root, which keeps copy sync working after a reboot without opening it.

**Not rooted:** grant the permissions once over ADB:

```bash
adb shell pm grant com.klip.app android.permission.READ_LOGS
adb shell appops set com.klip.app SYSTEM_ALERT_WINDOW allow
adb shell am force-stop com.klip.app
```

Then open the app again. If Android asks to allow access to device logs, allow it. After a phone reboot, open klip once to resume copy sync; Android shows that dialog only to a visible app.

## Project layout

```
klip/
├── cmd/klip/              # headless CLI entrypoint and wiring
├── cmd/klip-desktop/      # desktop composition root and runtime
├── domain/                # core types: ClipItem, Device, errors
├── clip/                  # use cases: receive, dedup, forward, history
├── internal/
│   ├── clipboard/x11/     # X11 clipboard writer and watcher
│   ├── transport/ws/      # WebSocket server and device sessions
│   ├── desktop/           # Wails service contract, frontend and assets
│   ├── pairing/           # pairing service and QR code
│   ├── discovery/         # mDNS advertisement
│   ├── security/          # certificate, tokens
│   ├── store/             # paired devices
│   ├── notify/            # desktop notifications
│   └── config/
└── packaging/             # nfpm config, launcher and application icon
```

Each command is a composition root. `cmd/klip` wires the headless CLI; `cmd/klip-desktop` wires Wails and its Linux adapters. The UI talks only to the contract in `internal/desktop`, not directly to transport or storage adapters.

## Security model

- Traffic is encrypted with TLS 1.3; the phone **pins** the laptop's certificate fingerprint at pairing time.
- Pairing uses a one-time token that expires after 3 minutes. Unpaired devices are rejected.
- Whoever scans the QR code first gets paired without a confirmation, so keep it private.
- Clipboard contents are never logged. The daemon keeps them in memory only; the phone caches the latest image received from the laptop so apps can paste it.

klip is designed for a trusted home or office network. It is not hardened for hostile networks.

## Known limitations

- **Copy sync relies on a workaround** for Android's background clipboard restriction. It can behave differently across Android versions and vendor ROMs.
- Some ROMs (for example HyperOS) kill background services. Enable autostart and remove battery restrictions for the app.
- After a phone reboot klip connects once the phone has been unlocked. An app that was force-stopped stays stopped until opened.
- A large photo may take a moment before it can be pasted as PNG.

## Roadmap

- [x] Daemon: WebSocket server and X11 clipboard (text and images)
- [x] QR pairing with certificate pinning
- [x] Screenshot sync
- [x] Copy sync, both directions
- [x] mDNS rediscovery and start on boot
- [x] Android: clipboard history, filters and Indonesian UI
- [x] Desktop app for the laptop (M7; validated on Linux Mint 22 / Cinnamon)
- [ ] Quick Settings tile and share sheet fallback
- [x] In-app permission setup (root)
- [x] `.deb` package (nfpm 2.49.2; build, inspection and installation validated on amd64)
- [ ] Wayland support
- [ ] Multiple devices

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[PolyForm Noncommercial 1.0.0](LICENSE). Free for noncommercial use; commercial use isn't allowed.
