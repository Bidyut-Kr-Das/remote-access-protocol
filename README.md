# RAP

RAP lets you see and control one of your Windows PCs from another, a bit like AnyDesk, for your own PCs. It is one app, and it connects through your own [Tailscale](https://tailscale.com) account, so there is no server to rent.

![The RAP window: this PC's ID and password on the left, a form to connect to another PC on the right](docs/images/main.png)

## Download and install

<!-- release:start -->
**Latest release: [`v3.0.0`](https://github.com/Bidyut-Kr-Das/remote-access-protocol/releases/tag/v3.0.0)** (2026-12-31) · [release notes](https://github.com/Bidyut-Kr-Das/remote-access-protocol/releases/tag/v3.0.0) · [installer](https://github.com/Bidyut-Kr-Das/remote-access-protocol/releases/download/v3.0.0/RAP-Setup-3.0.0.exe) · [portable rap.exe](https://github.com/Bidyut-Kr-Das/remote-access-protocol/releases/download/v3.0.0/rap.exe) · [checksums](https://github.com/Bidyut-Kr-Das/remote-access-protocol/releases/download/v3.0.0/SHA256SUMS.txt)
<!-- release:end -->

You need Windows 10 (version 1809 or later) or Windows 11, 64-bit, on both PCs.

A v3 release has three files. Pick the installer or the portable app:

| File | What it is |
|---|---|
| `RAP-Setup-<version>.exe` | Installer. Installs for your user only, so it does not ask for administrator rights. It can add a desktop shortcut and start RAP when you sign in to Windows. |
| `rap.exe` | Portable app. Put it anywhere and run it. It still keeps its settings in `%LocalAppData%\RAP`. |
| `SHA256SUMS.txt` | Checksums of the two files above. |

### Windows will warn you

The files are not code-signed. Windows SmartScreen may say "Windows protected your PC". Check the file first (below), then choose **More info** and **Run anyway**.

### Check your download

In PowerShell, in the folder with the files (use the version you downloaded):

```powershell
Get-FileHash .\RAP-Setup-3.0.0.exe -Algorithm SHA256
Get-Content .\SHA256SUMS.txt
```

The long code from the first command must match the line for that file in the second. Capital and small letters do not matter.

If you have the [GitHub CLI](https://cli.github.com), you can also check that the file was built by this project's release workflow:

```powershell
gh attestation verify .\RAP-Setup-3.0.0.exe --repo Bidyut-Kr-Das/remote-access-protocol
```

## First start

Do this once on **each** PC:

1. Open RAP.
2. Press **Sign in to Tailscale**. Your browser opens.
3. Sign in. Use the **same account** on both PCs.

Tailscale is a service that makes a private, encrypted network between your own devices, also when they are in different places. It is built into RAP, so you do not install anything else. A free Tailscale account (the Personal plan) is enough.

Each PC shows up in your Tailscale account as a device named `rap-<its 9-digit ID>`.

The same account means the same Tailscale user. Another person in your Tailscale network, a device shared with you, or a tagged device cannot connect.

## Connect to another PC

1. On the other PC, open RAP and read its **ID** (9 digits) and **Password** (like `abcd-2345`).
2. On your PC, type them under **Connect** and press **Connect**. Capitals and the dash in the password do not matter.

Both have a copy button, so you can send them to yourself or to the person at the other PC.

The **Saved PCs** tab keeps up to 3 PCs you have connected to. You can name them. Passwords are not saved: you type the password each time. Named PCs are never pushed out, so if all 3 have names, a new PC is not added until you remove one.

If the connection drops, the window shows **Reconnecting** and keeps trying. Close the window to stop.

Text you copy on one PC can be pasted on the other (text only, up to 256 KB). This works while the viewing window is in front. What you copy while you work in other windows stays on your PC until you go back to the viewing window; then the last text you copied is sent.

## When someone views your PC

![The RAP window while being viewed: a teal panel with the viewer's ID, time connected, delay and a Disconnect them button](docs/images/shared.png)

The left side of RAP turns teal. It shows who is connected, for how long, and the delay. Press **Disconnect them** to end it.

Windows also shows a notification when someone connects, even if the window is closed. If you turned notifications off, or Do not disturb is on, look at the window or the log instead.

- **Sharing switch.** Turn it off and nobody can connect to this PC. While someone is connected the switch is not in the window: right-click the tray icon and untick **Share this PC**, which also disconnects them.
- **New password.** RAP makes the password for you. The round-arrow button makes a new one. It is hidden while someone is connected. To shut a person out: disconnect them first, then make a new password or turn sharing off.

While a session is running, RAP keeps the shared PC and its screen from going to sleep.

## Tray icon and starting with Windows

Closing the window does not quit RAP. It stays next to the clock and can still be reached. Click the tray icon to open the window. Right-click it for **Open RAP**, **Share this PC** and **Quit**. A **Get RAP** line appears there when a newer release exists.

To start RAP with Windows, tick **Start RAP when I sign in to Windows** in the installer (it is off by default). It then starts hidden in the tray. With the portable `rap.exe`, make your own startup shortcut, with `-hidden` after the file name if you want it to start in the tray.

**The other PC must be on, signed in to Windows, unlocked and awake, with RAP running.** RAP cannot wake it or sign in for you. Set its Windows power settings so it does not go to sleep on its own.

## Keyboard and mouse while viewing

While the viewing window is in front, your mouse and keyboard work on the other PC. This includes the Windows key, Alt+Tab and Alt+F4.

RAP itself keeps only these two on your PC:

| Keys | What happens on your PC |
|---|---|
| **F11** | Full screen on and off |
| **Ctrl+Alt+Del** | Your own Windows security screen. You cannot send it to the other PC. |

**To leave:** press F11 if you are in full screen, then close the window with its **X** button. That ends the session. To use your own PC without ending it, click outside the window or minimise it.

## Security

- **Only your own Tailscale account can reach your PC.** RAP listens only inside Tailscale. On your local network and the internet, only Tailscale's own encrypted port is open.
- **A password on top of that.** The password is never sent. Each side proves that it knows it (using a method called CPace), so someone who records the traffic cannot try passwords against it later.
- **Guessing is slowed down.** 5 wrong passwords from one device, or 30 from all devices together, lock further tries until 1 minute passes without a counted try.
- **Encrypted from end to end**, including when the traffic goes through a Tailscale relay.
- **Settings** are in `%LocalAppData%\RAP\settings.json`: the ID, the sharing switch, saved PCs and the password. Only the password is encrypted, with Windows data protection for your Windows user on that PC. The rest of that file, and your Tailscale sign-in in `%LocalAppData%\RAP\tailscale`, are ordinary files in your user profile.
- **What RAP sends elsewhere:** it talks to Tailscale (with Tailscale's log upload turned off), and release builds ask GitHub once a day whether there is a newer version. Nothing is downloaded or installed by itself.

It does **not** protect you against:

- Someone who controls a device on your Tailscale account **and** knows the password. They get full control as your Windows user.
- Malware, or another person, on either PC. Programs running as your Windows user can read what you can read, including the password. During a session the clipboard is shared both ways while the viewing window is in front.
- A device on your account that keeps guessing wrong on purpose, to lock everyone out for a while.

So protect your Tailscale account well, and keep the password private.

## Limits of v3.0

- You cannot click administrator (UAC) prompts, use windows that run as administrator, or type on the lock screen or sign-in screen.
- No audio.
- No file transfer. The clipboard carries text only.
- One viewer at a time.
- Main screen only.
- Windows only.
- No connecting to PCs outside your own Tailscale account.
- v3 does not talk to v2.

## Troubleshooting

| You see | Try this |
|---|---|
| "That PC is offline" | Check the ID. On the other PC: is it on and awake, is RAP running, is **Sharing** on, does it say "Tailscale connected", and is it the same account? |
| "Wrong password" | Read the password again on the other PC. It may have been changed there. |
| "Too many wrong passwords" | Wait a minute. |
| "Someone else is connected to that PC" | Only one viewer at a time. |
| "Could not connect" | Check the internet on both PCs. Check that both run the same version of RAP. |
| "Signed out" after months of use | Tailscale sign-ins expire, by default after 180 days. Press **Sign in to Tailscale** again. See below to turn expiry off. |
| Slow or jerky picture | Check whether the connection is direct or relayed (below). |
| Black or frozen picture, or RAP logs `host: encoder:` errors | Try software encoding (below). |

### Stop the sign-in from expiring

Open the [Machines page](https://console.tailscale.com/admin/machines) of the Tailscale admin console, open the menu of the `rap-<ID>` device and choose **Disable key expiry**. A PC with expiry off stays signed in until you remove it, so do this only for PCs you trust. See [Tailscale's page on key expiry](https://tailscale.com/docs/features/access-control/key-expiry).

### Read the log

The log is `%LocalAppData%\RAP\rap.log` (paste that into the File Explorer address bar; the older part is `rap.log.1`). It contains RAP IDs and device names, so look it over before you share it.

When a session starts or reconnects, the viewing PC logs `connected to <id>, direct` or `connected to <id>, relayed through <region>`. The shared PC logs `<name> (<id>) is viewing this PC, ...` with the same ending. **Direct** is the fast path. **Relayed** means a Tailscale relay is carrying the traffic, which is slower. The line shows the path at that moment only; Tailscale can change it later.

During a session the shared PC also writes a `host:` line every 2 seconds with the picture size, frames per second, link speed, round-trip time and encoder (`h264-hardware` or `h264-software`).

### Force software encoding

This matters on the **shared** PC. Quit RAP from its tray icon first, then in PowerShell:

```powershell
$env:RAP_SOFTWARE_CODEC='1'; & "$env:LOCALAPPDATA\Programs\RAP\rap.exe"
```

For the portable app, use the path to your `rap.exe`. It lasts until you quit RAP.

## Upgrading from v2

v2 was two programs, `raphost.exe` and `rapview.exe`. v3 replaces both with RAP, and the two versions cannot talk to each other, so upgrade both PCs.

1. Stop the old programs and delete `raphost.exe` and `rapview.exe`, along with any shortcut or startup entry you made for them.
2. Install v3 and sign in.
3. Optional: in the Tailscale [Machines page](https://console.tailscale.com/admin/machines), remove the old devices. They are named `rap-<computer name>` and `rapview-<computer name>`. Keep the ones named `rap-` followed by 9 digits: those are v3.
4. Optional: delete the old sign-in folders `%AppData%\tsnet-raphost` and `%AppData%\tsnet-rapview`.

## How it works

Both PCs run the same `rap.exe`. The viewer finds the other PC by its ID among your Tailscale devices, proves the password over a short TCP connection, and then video, input and clipboard travel over WebRTC on UDP. All of it runs inside Tailscale. The screen is sent as H.264 video, and its size and frame rate follow the speed of the link.

```mermaid
flowchart LR
  subgraph V[Viewing PC]
    VA[rap.exe]
  end
  subgraph H[Shared PC]
    HA[rap.exe]
  end
  VA -- "TCP 7733: password proof, offer, answer" --> HA
  VA <-- "UDP: WebRTC video, input, clipboard" --> HA
```

The details are in [docs/protocol-design.md](docs/protocol-design.md).

## Building

You need Windows, the Go version named in [go.mod](go.mod) (1.27.3 or later), and, for the installer, [Inno Setup 6](https://jrsoftware.org/isinfo.php).

```powershell
git clone https://github.com/Bidyut-Kr-Das/remote-access-protocol.git
cd remote-access-protocol
powershell -ExecutionPolicy Bypass -File installer\build.ps1 -Version 3.0.0
```

[installer/build.ps1](installer/build.ps1) writes `rap.exe`, the installer and `SHA256SUMS.txt` into `dist\`. Without Inno Setup it skips the installer; use `-Iscc <path to ISCC.exe>` if it is somewhere unusual. Add `-Test` to run `gofmt`, `go vet`, the tests and `govulncheck` first, as CI does. Outside CI it runs all tests, including the timing-sensitive ones.

For a quick build of just the app:

```powershell
go build -tags ts_omit_peerapiserver -ldflags "-H windowsgui" -o rap.exe ./cmd/rap
```

The tag keeps Tailscale from opening an extra port on your local network.

### Tests

```powershell
go test ./...          # everything
go test -short ./...   # what CI runs: skips the tests that need a real screen and encoder
```

Some tests check speed and delay, so they can fail on a busy PC. Run them on an idle one.

Some tests run over a simulated bad link (delay, loss, low speed) from `internal/netsim`, so one PC is enough:

```powershell
go test -v -run TestStream ./internal/link
go test -v -run TestOverBadLinks ./internal/host
```

The end-to-end test runs two copies of the app on one PC over a private Tailscale network made for the test. It opens windows and uses your real screen, so it runs only when you ask:

```powershell
$env:RAP_E2E='30s'; go test -run EndToEnd -v ./cmd/rap; Remove-Item Env:RAP_E2E
```

To save screenshots of every state of the window, with made-up data:

```powershell
mkdir shots; go run -tags uishot ./internal/ui/cmd/uishot -shots shots -scale 1.5
```

## Project layout

| Folder | What is in it |
|---|---|
| `cmd/rap` | The app: startup, log, update check |
| `internal/app` | Sessions, sharing, saved PCs, settings |
| `internal/ui` | The main window |
| `internal/viewer` | The window that shows the other PC (runs as a second process) |
| `internal/host` | The shared side: sends the screen, applies input |
| `internal/link` | Password proof and the WebRTC connection |
| `internal/tailnet` | Built-in Tailscale |
| `internal/protocol` | Message formats |
| `internal/capture`, `internal/h264` | Screen capture and video encoding |
| `internal/input`, `internal/clipboard`, `internal/view`, `internal/tray` | Input, clipboard, picture geometry, tray icon |
| `internal/netsim` | Simulated bad link for tests |
| `installer` | Build script and installer |
| `docs` | Protocol design and images |

## Releasing

1. Merge the work into `main`.
2. Tag it and push the tag, for example `v3.0.0`.

The [build workflow](.github/workflows/release.yml) then checks, tests and builds, records build provenance, and publishes a GitHub release with the installer, `rap.exe`, `SHA256SUMS.txt` and generated notes. A tag with a `-` in it (like `v3.0.0-rc.1`) is published as a pre-release. For other tags, it also rewrites the download block near the top of this README on `main`.

## Fonts

RAP includes IBM Plex Sans, © IBM Corp., under the SIL Open Font License 1.1. See [internal/ui/font/LICENSE.txt](internal/ui/font/LICENSE.txt).
