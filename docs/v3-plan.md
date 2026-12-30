# RAP v3: one app, Tailscale built in, adaptive streaming

**Goal:** open the app, see your ID and password, type another PC's ID and password, connect. No rented server. Stays in Go.

## Decisions to confirm
- **One application is better.** `rap.exe` both shares and views: one download, one version, one UI. Each viewing session runs as its own process of the same exe, so a viewer crash cannot stop sharing.
- **Keep Tailscale, built into the app.** Its servers find the other PC, and relay only when a direct connection fails. No server to rent or run. Each PC signs in to Tailscale once, and both must be on the same Tailscale network.
- **WebRTC through Pion (Go)** for streaming, running inside the Tailscale connection. It provides loss recovery and bandwidth estimation. Not yet proven over embedded Tailscale; step 2 tests that.
- **v3 does not talk to v2.** Both PCs must update.

## Screen
- Left: "This PC" with ID and password (a copy button each), new password, sharing on/off, and Tailscale status: connected, signed out or offline, which account, switch account. Dark mode only.
- Right: "Connect to" with ID, password, Connect button. Bottom: status and clear errors (offline, wrong password, busy).
- Every window uses Windows' own title bar. While viewing it shows only the ID. The control panel hides, and closing the viewing window disconnects and brings it back.
- The keyboard goes to the other PC only while the viewing window is active; no special key to release it.
- "Saved PCs" tab: last 3 PCs, optional names, passwords never saved. Named ones stay; the oldest unnamed one makes room.
- Signing out of or switching Tailscale asks for confirmation first.
- Built with Ebiten, which the viewer already uses. While someone is connected, the host shows a visible notice with a Disconnect button.

## Build order
1. **Baseline:** log round trip, loss, fps and stage times. Add a one-PC bad-link simulator (delay, loss, low bandwidth, cut link) and record v2.1 results.
2. **Transport trial, throwaway:** H.264 over Pion against v2.1 on the same simulated links, then over embedded Tailscale. Continue only if it works there and clearly wins.
3. **IDs:** each PC gets a fixed 9-digit ID, used as its Tailscale device name (`rap-123456789`), so an IP change does not matter. Log whether the path is direct or relayed.
4. **Security:** Tailscale encrypts the link between the PCs. Listen only on Tailscale, never on the open network. Random password by default, lockout after failed attempts.
5. **Streaming:** video over UDP; keys, clicks and clipboard on a reliable channel; mouse movement on a lossy one. Bitrate, fps and resolution follow the estimated bandwidth; keyframe on request.
6. **Recovery:** restart the connection after network drops, keep the last picture, release held keys quickly, and let the same viewer reclaim its own session.
7. **One app and UI:** you approve an HTML mock-up first (`v3-ui-layouts.html`, next to this plan). Then merge the v2 host and viewer programs into `cmd/rap`, add the screen above and first-time Tailscale sign-in, then remove the old TCP protocol.
8. **GPU pipeline:** capture, convert, encode and decode on the GPU, with the current software path as fallback. Send the cursor separately.
9. **Release:** installer, tray icon, log files, signed update check, docs, long-run test on two real PCs. You push and publish.

## Done when
- On the simulator at 100 ms delay and 2% loss: at least 30 fps at 1080p with enough bandwidth, and no frozen input.
- A 10-second network cut recovers without retyping anything. An 8-hour session has no crash or memory growth.
- These are targets, not promises; step 1 may change them.

## Not in v3.0
- Own server, connecting to people outside your Tailscale network, audio, file transfer, phones, Mac/Linux, multiple viewers, accounts, address book.
- Control of admin prompts and the Windows lock screen. This needs a Windows service, so it waits for v3.1 (agreed).

## Needed from you
- Will every PC you connect to be on your own Tailscale network?
