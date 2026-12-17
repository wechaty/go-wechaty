# wechaty-puppet-linux

`wechaty-puppet-linux` is a pure-Go (`CGO_ENABLED=0`) `go-wechaty` puppet implementing the native Linux WeChat MMTLS/CDN protocol directly in Go—without requiring CGO, an external Node.js gateway, or a gRPC puppet service.

## Features

- **QR Login & Multi-Stage Session Recovery**:
  - Emits login QR codes as PNG data URIs (`data:image/png;base64,...`) via `OnScan` and raw PNG bytes via `Options.OnQRCode`.
  - When `Options.StateDir` (or custom `Options.Store` + `Options.KeyProvider`) is configured, login credentials, sync cursors, and online contact/room inventory are persisted locally and automatically recovered across restarts (`auto-auth` -> `session` -> `saved-device` -> `qr`).
- **Messaging & Media**:
  - Direct and chatroom text messages (including `@mention` parsing and outgoing mention formatting).
  - Quote/refer message parsing (`ReferMessagePayload`), contact card send/receive (`MessageSendContact`, `MessageContact`), static location pin send/receive (`MessageSendLocation`, `MessageLocation`), URL link card send/receive (`MessageSendURL`, `MessageURL`), and native message forwarding (`MessageForward`) and recall (`MessageRecall`).
  - CDN media upload and download: images (`MessageImage`, `MessageSendFile`), file attachments, video, and SILK v3 voice messages (with optional `Options.VoiceTranscoder` hook for non-SILK audio).
- **Contacts, Rooms & Friendships**:
  - Startup contact/room bootstrap and incremental sync (`NewSync`) plus long-link push notifications.
  - Contact lookup, hydration (`HydrateContacts`), remark/alias updates (`SetContactAlias`), contact tags (`TagContactList`, `TagContactAdd`, `TagContactRemove`, `TagContactDelete`), and avatars (`ContactAvatar`).
  - Room creation, member add/remove, topic updates, announcement read/clear/update, invite QR code (`RoomQRCode`), quit (`RoomQuit`), and room join/leave/topic events.
  - Friend search by WeChat ID (`FriendshipSearchWeixin`), friend requests (`FriendshipAdd`), and incoming friendship approval (`FriendshipAccept`).

## Quick Start

```go
package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/wechaty/go-wechaty/wechaty"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
	puppetlinux "github.com/wechaty/go-wechaty/wechaty-puppet-linux"
	"github.com/wechaty/go-wechaty/wechaty/user"
)

func main() {
	p, err := puppetlinux.NewPuppetLinux(puppetlinux.Options{
		StateDir:     ".state/wechaty-linux",
		ComputerName: "go-wechaty-linux",
	})
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	bot := wechaty.NewWechaty(wechaty.WithPuppet(p))
	bot.OnScan(func(_ *wechaty.Context, qrCode string, status schemas.ScanStatus, _ string) {
		log.Printf("scan status: %s (PNG data URI length: %d)", status, len(qrCode))
	})
	bot.OnLogin(func(_ *wechaty.Context, self *user.ContactSelf) {
		log.Printf("logged in: %s", self.ID())
	})
	bot.OnMessage(func(_ *wechaty.Context, msg *user.Message) {
		if msg.Self() || msg.Type() != schemas.MessageTypeText {
			return
		}
		if msg.Text() == "#ding" {
			_, _ = msg.Say("dong")
		}
	})

	if err := bot.Start(); err != nil {
		log.Fatal(err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
}
```

See [examples/linux-bot/main.go](../examples/linux-bot/main.go) for a complete runnable example that saves QR PNG images with `0600` permissions and renders the QR code in the terminal.

## QR Code Handling

Unlike web/gateway puppets that pass a QR URL string to `OnScan`, `wechaty-puppet-linux` provides the raw QR image bytes:

- `OnScan` receives `qrCode` formatted as `data:image/png;base64,<base64-png>`.
- `Options.OnQRCode` receives the raw `[]byte` PNG directly when a new challenge starts.

## Persistence & Security

- Login tickets (`ticket.bin`), key files (`ticket.key`), and sync cursors (`sync-cursor-*.bin`) are encrypted at rest with AES-256-GCM when `StateDir` (or `Store` + `KeyProvider`) is configured.
- Local state directories are created and verified with `0700` permissions and sensitive files with `0600` permissions.
- For server deployments or custom secret management, supply `Options.Store` and `Options.KeyProvider` (e.g. backed by a KMS or Vault).
- Leave `StateDir` and `Store` empty (or set `DisablePersistence: true`) to run purely in memory without persisting credentials to disk.
- QR codes and persisted credential files are login secrets: never commit them to version control or expose them publicly.

## Notices

See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) for third-party license notices.
