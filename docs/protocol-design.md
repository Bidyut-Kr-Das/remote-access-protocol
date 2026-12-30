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

Both connections run inside Tailscale, which is built into the app (`tsnet`, log upload off). Tailscale encrypts them and takes a direct path, or a relay when it cannot. RAP listens only on the Tailscale address, never on the local network.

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
| `control` | 0 | reliable, ordered | screen size, cursor picture, bye, buttons, wheel, keys, release | 65,541 bytes |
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
| `0x20` | MouseMove | viewer | `u16` x, `u16` y in host screen pixels |
| `0x21` | Button | viewer | `u8` button (1 left, 2 right, 3 middle, 4 back, 5 forward), `u8` down |
| `0x22` | Wheel | viewer | `i16` dx, `i16` dy |
| `0x23` | Key | viewer | `u16` Windows virtual-key code (1 to 0xFE), `u8` down |
| `0x24` | Release | viewer | empty; lift everything held |
| `0x30` | Ping | either | `u64` sender's time |
| `0x31` | Pong | either | `u64` copied from the ping |
| `0x40` | Clipboard | either | UTF-8 text, at most 256 KiB |

A message with a wrong length, type or value ends the session. Input sent by a host is ignored.

## Limits and timeouts

| What | Value |
|---|---|
| Handshake, including connection setup | 15 s |
| Unfinished handshakes at once | 4 |
| Handshake blob | 16 KiB (first CPace message: 48 bytes) |
| Viewers at once | 1; the same Tailscale address may take over its own dropped session |
| Wrong passwords | 5 from one address, or 30 in total, then locked out until 1 minute without a counted try |
| Ping | every 250 ms from both ends |
| Link counted as lost | 4 s of silence |
| Host releases held keys | 1.5 s of silence |
| Unsent data | above 4 KiB mouse positions are dropped; above 1 MiB the session ends |

A viewer that loses the link keeps the window and retries with growing pauses, up to 3 s, until it succeeds, the user closes the window, or the host answers wrong password, busy or version mismatch.

## Lost video packets

- The viewer asks again (NACK) for a missing packet, again after 1.25 round trips (at least 30 ms). The host keeps the last 4096 packets.
- If a packet is still missing after 4 round trips (at least 400 ms), the viewer stops waiting, asks for a keyframe (PLI) and resumes from it. The last picture stays on screen meanwhile.
- The host also gets a keyframe request when the viewer's decoder fails.

## Bandwidth and picture size

The viewer reports packet arrival times (transport-wide congestion control). The host estimates the link with Google congestion control (Pion `gcc`): start 1200 kbps, range 150 to 20000 kbps.

- The encoder gets 87% of the estimate. It drops at once when the estimate falls, and rises in steps of at most 25%.
- Captures are skipped while more than 120 ms of data would be waiting, so a slow link loses frames instead of adding delay.
- Size and frame rate follow the encoder budget. Going down takes 0.5 s, going up 3 s.

| Budget from (kbps) | Width | fps |
|---|---|---|
| 7000 | 1920 | 60 |
| 2500 | 1920 | 30 |
| 1800 | 1600 | 30 |
| 1200 | 1280 | 30 |
| 650 | 1280 | 20 |
| 380 | 1280 | 15 |
| 200 | 960 | 15 |
| 0 | 640 | 10 |

If scaling and encoding take over 45 ms, the width is reduced (not below 1280) for 30 s.

## Security

Protected against:

- Others on the local network or internet: nothing listens there, and Tailscale encrypts the traffic.
- Other Tailscale accounts, including devices shared into yours: refused before the password step.
- Guessing the password: each try needs a live connection, is rate limited, and recorded traffic does not help to guess offline.
- Someone between the two PCs, including a relay: without the password they cannot swap in their own WebRTC keys.

Not protected against:

- Anyone who has both a device on your Tailscale account and the password. They get full control as your Windows user.
- Malware or another person already using either PC. The clipboard is synced both ways during a session.
- A device on your account making wrong guesses to lock everyone out for a while.
- Admin prompts and the lock screen cannot be controlled (planned for v3.1).

## Measured on simulated links

12 s per run. v2.1 is one TCP connection with a 3-frame window at 4 Mbps, which is how v2.1 streams. These runs sent filler frames at the estimated rate, not the output of a real encoder.

| Link | Version | fps | Frame delay p50 | p95 | Longest gap or freeze |
|---|---|---|---|---|---|
| Good: 20 ms RTT, 50 Mbps | v2.1 | 29.8 | 13 ms | | |
| | WebRTC trial | 29.8 | 47 ms | | |
| | v3 link | 30.0 | 14 ms | | 63 ms |
| 1.5 Mbps, 60 ms RTT | v2.1 | 10.5 | 250 ms | | |
| | v3 link | 29.9 | 63 ms | | 73 ms |
| 100 ms RTT, 2% loss | v2.1 | 3.8 | 658 ms | | 643 ms |
| | v3 link | 29.9 | 58 ms | 161 ms | 268 ms |
| 200 ms RTT, 2% loss | v2.1 | 3.3 | 556 ms | | 805 ms |
| | v3 link | 29.9 | 210 ms | 468 ms | 690 ms |
