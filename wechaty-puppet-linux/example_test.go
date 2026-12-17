package puppetlinux_test

import (
	"fmt"
	"time"

	"github.com/wechaty/go-wechaty/wechaty"
	puppetlinux "github.com/wechaty/go-wechaty/wechaty-puppet-linux"
	"github.com/wechaty/go-wechaty/wechaty-puppet/schemas"
)

// Example demonstrates constructing PuppetLinux and attaching it to Wechaty.
func Example() {
	p, err := puppetlinux.NewPuppetLinux(puppetlinux.Options{
		DisablePersistence: true,
		LoginTimeout:       5 * time.Minute,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = p.Close() }()

	w := wechaty.NewWechaty(wechaty.WithPuppet(p))
	w.OnScan(func(_ *wechaty.Context, qr string, _ schemas.ScanStatus, data string) {
		_, _ = qr, data
	})
	w.OnReady(func(*wechaty.Context) {})
}
