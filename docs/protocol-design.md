# RAP v3 protocol

How two copies of `rap.exe` talk. The code is the reference: `internal/tailnet`, `internal/link`, `internal/protocol`, and `internal/host` for how video adapts. v3 does not talk to v2.

## Layers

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

Both connections run inside Tailscale, which is built into the app (`tsnet`, log upload off). Tailscale encrypts them and takes a direct path, or a relay when it cannot. RAP listens only on the Tailscale address, never on the local network. Release builds also leave out Tailscale's "PeerAPI" (build tag `ts_omit_peerapiserver`), which would open a TCP port on every network. What stays open there is the UDP port of Tailscale's encrypted transport. RAP listens as long as it runs; with sharing off it hangs up on callers.

## Finding a PC

Each PC picks a random 9-digit ID once and joins Tailscale under the device name `rap-<ID>`. To connect, the viewer looks for an online device of the same account with that name.

## Handshake

The viewer opens a TCP connection to port 7733. The host first asks Tailscale who is calling and drops callers that are tagged devices or belong to another account.

Then comes a password proof with CPace, a password-authenticated key exchange (`filippo.io/cpace`). Its context is `viewer`, the host's ID and the 5-byte hello.

```mermaid
sequenceDiagram
  participant V as Viewer
  participant H as Host
  V->>H: "RAP3" 0x01
  V->>H: CPace message A
  H->>V: status, CPace message B
  V->>H: MAC(key, "viewer", offer) + offer
  H->>V: status, MAC(key, "host", offer, answer) + answer
  V-->>H: ICE, DTLS, data channels and video over UDP
```

- After the hello, each message is a blob: `u16` big-endian length, then the bytes.
- Host blobs start with a status byte: 0 OK, 1 wrong password, 2 busy, 3 locked out, 4 version mismatch.
- A MAC is HMAC-SHA256 under the CPace key, over the role name and then each part with a `u32` length in front.
- `offer` and `answer` are WebRTC session descriptions as JSON. They carry the DTLS certificate fingerprints, so the MACs tie the WebRTC keys to the password.
- The TCP connection is closed when the handshake ends.

### Keys

| Key | From | Used for |
|---|---|---|
| Tailscale (WireGuard) keys | Tailscale | everything between the two PCs |
| CPace session key | password, per connection | the two MACs only |
| DTLS certificate and keys | Pion, per connection | data channels (SCTP over DTLS) and video (SRTP) |

## Channels

| Channel | Stream ID | Delivery | Carries | Longest message |
|---|---|---|---|---|
| `control` | 0 | reliable, ordered | screen size, cursor picture, bye, buttons, wheel, keys, release, and the mouse position just before each button or wheel | 65,541 bytes |
| `fast` | 1 | unordered, never resent | mouse movement, host cursor position, ping, pong | 16 bytes |
| `clip` | 2 | reliable, ordered | clipboard text | 262,145 bytes |
| video track | RTP, payload type 96 | NACK and keyframe requests | H.264, `packetization-mode=1` | 8 MiB a frame |

Both ends create the three data channels in advance. A peer that opens another one is disconnected.

## Messages

One message per data channel message: a type byte, then the payload. Integers are big-endian.

| Type | Name | From | Payload |
|---|---|---|---|
| `0x01` | Screen | host | `u16` width, `u16` height |
| `0x02` | Cursor | host | `u8` hotX, hotY, width, height (1 to 128), then premultiplied RGBA |
| `0x03` | CursorPos | host | `u16` x, `u16` y, `u8` visible |
| `0x04` | Bye | either | empty; ended on purpose, do not reconnect |
| `0x20` | MouseMove | viewer | `u16` x, `u16` y in host screen pixels, `u16` number |
| `0x21` | Button | viewer | `u8` button (1 left, 2 right, 3 middle, 4 back, 5 forward), `u8` down |
| `0x22` | Wheel | viewer | `i16` dx, `i16` dy |
| `0x23` | Key | viewer | `u16` Windows virtual-key code (1 to 0xFE), `u8` down |
| `0x24` | Release | viewer | empty; lift everything held |
| `0x30` | Ping | either | `u64` sender's time |
| `0x31` | Pong | either | `u64` copied from the ping |
| `0x40` | Clipboard | either | UTF-8 text, at most 256 KiB |

The fast channel does not keep order, so mouse positions are numbered and one that a later one overtook is dropped. Before each button or wheel message the position is sent again on the control channel, so a click lands where it was aimed however bad the link is.

A message with a wrong length, type or value ends the session. Input sent by a host is ignored.

## Limits and timeouts

| What | Value |
|---|---|
| Handshake, including connection setup | 15 s |
| Unfinished handshakes at once | 12, and 3 from one address |
| Handshake blob | 16 KiB (first CPace message: 48 bytes) |
| Viewers at once | 1; the same Tailscale address may take over its own dropped session |
| Wrong passwords | 5 from one address, or 30 in total, then locked out until 1 minute without a counted try |
| Ping | every 250 ms from both ends |
| Link counted as lost | 4 s of silence |
| Host releases held keys | 1.5 s of silence |
| Ending a session | nothing more is let in at once; the connection closes within 1.3 s |
| Unsent data | above 4 KiB mouse positions are dropped; above 1 MiB the session ends |

A viewer that loses the link keeps the window and retries with growing pauses, up to 3 s, until it succeeds, the user closes the window, or the host answers wrong password, busy or version mismatch.

## Lost video packets

- The viewer asks again (NACK) for a missing packet, again after 1.25 round trips (at least 30 ms). The host keeps the last 4096 packets.
- If a packet is still missing after 4 round trips (at least 400 ms), the viewer stops waiting, asks for a keyframe (PLI) and resumes from it. The last picture stays on screen meanwhile.
- The host also gets a keyframe request when the viewer's decoder fails.

## Bandwidth and picture size

The viewer reports packet arrival times every 50 ms (transport-wide congestion control). The host estimates the link from them with its own estimator, `internal/link/rate.go`, because Pion's `gcc` stayed near 1 Mbps on a perfect link when the screen was mostly quiet. It starts at 1500 kbps and stays between 150 and 20000 kbps.

- Each packet's trip is compared with the fastest recent one. When even the quickest packets wait over 50 ms, a queue is standing: the estimate drops to 80% of what really got through.
- It grows only while the link is being used, slowly near the rate that last proved too much, and holds while the screen is quiet.
- On a far, lossy link (over 100 ms and 0.4% loss) it is also capped, because each lost packet costs its frame a round trip and smaller frames mostly arrive whole.
- A frame leaves at 2.5 times the estimate, and at 1.2 times after the first 100 ms, so a keyframe does not flood the link.
- The encoder gets 87% of the estimate. It drops at once when the estimate falls, and rises in steps of at most 25%.
- Captures are skipped while more than 120 ms of data would be waiting, so a slow link loses frames instead of adding delay.
- Size and frame rate follow the estimate. Going down takes 0.5 s below 85% of the row's rate, going up 2 s.

| Estimate from (kbps) | Width | fps |
|---|---|---|
| 6000 | 1920 | 60 |
| 3000 | 1920 | 30 |
| 2400 | 1920 | 20 |
| 1800 | 1600 | 20 |
| 800 | 1280 | 20 |
| 450 | 1280 | 15 |
| 220 | 960 | 15 |
| 0 | 640 | 10 |

If scaling and encoding take over 45 ms, the width is reduced (not below 1280) for 30 s.

## Security

Protected against:

- Others on the local network or internet: only Tailscale's encrypted UDP transport is open there.
- Other Tailscale accounts, including devices shared into yours: refused before the password step.
- Guessing the password: each try needs a live connection, is rate limited, and recorded traffic does not help to guess offline.
- Someone between the two PCs, including a relay: without the password they cannot swap in their own WebRTC keys.

Not protected against:

- Anyone who has both a device on your Tailscale account and the password. They get full control as your Windows user.
- Malware or another person already using either PC. The clipboard is synced both ways while the viewing window has the focus.
- A device on your account making wrong guesses to lock everyone out for a while.
- Admin prompts and the lock screen cannot be controlled (planned for v3.1).

## Measured on simulated links

On one PC (AMD Radeon 780M), 12 to 16 s per run, so the numbers vary by run. Real use between two PCs may differ.

The real thing: a moving 1080p picture through the real encoder and decoder (`go test -v -run OverBadLinks ./internal/host`, six runs).

| Link | First picture | fps | Delay p50 | p95 | Longest freeze | Size |
|---|---|---|---|---|---|---|
| 20 Mbps, 100 ms RTT, 2% loss | 1.3 to 1.5 s | 60 (44 in one run) | 72 ms | 173 to 237 ms | 140 to 271 ms | 1920x1080 |
| 1.5 Mbps, 60 ms RTT | 1.7 to 2.6 s | 20 | 90 ms | 147 to 203 ms | 259 to 288 ms | 1280x720 |
| 400 kbps, 60 ms RTT | 5 to 8 s | 7 to 12 | 110 ms | 240 to 550 ms | 0.8 to 1.5 s | 960x544 |

Below about 500 kbps the first picture is slow, because the first keyframes are too large for the link.

Against v2.1, with filler frames at the estimated rate, 30 a second (`go test -v -run TestStream ./internal/link`). v2.1 is one TCP connection with a 3-frame window at 4 Mbps, which is how v2.1 streams. v3 sent up to 20 Mbps, so its frames were several times larger.

| Link | Version | fps | Frame delay p50 | p95 | Longest gap |
|---|---|---|---|---|---|
| Good: 20 ms RTT, 50 Mbps | v2.1 | 29.8 | 13 ms | | |
| | v3 link | 29.9 | 22 ms | 23 ms | 55 ms |
| 1.5 Mbps, 60 ms RTT | v2.1 | 10.5 | 250 ms | | |
| | v3 link | 30.0 | 61 ms | 134 ms | 90 ms |
| 100 ms RTT, 2% loss | v2.1 | 3.8 | 658 ms | | 643 ms |
| | v3 link | 30.0 | 128 ms | 189 ms | 253 ms |
| 200 ms RTT, 2% loss | v2.1 | 3.3 | 556 ms | | 805 ms |
| | v3 link | 30.0 | 278 ms | 466 ms | 495 ms |
