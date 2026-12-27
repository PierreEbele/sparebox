// Package tray shows on the desktop whether this machine is being used.
package tray

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"os/exec"
	"time"

	"fyne.io/systray"

	"github.com/PierreEbele/sparebox/internal/worker"
)

// icon draws a box: hollow when idle, filled when working, grey when off.
func icon(c color.NRGBA, full bool) []byte {
	const n = 64
	m := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := range n {
		for x := range n {
			dx, dy := math.Abs(float64(x)-31.5), math.Abs(float64(y)-31.5)
			d := math.Hypot(max(dx-16, 0), max(dy-16, 0)) - 10 // rounded square
			if d < 0 && (d > -7 || full && max(dx, dy) < 13) {
				m.SetNRGBA(x, y, c)
			}
		}
	}
	var b bytes.Buffer
	png.Encode(&b, m)
	return b.Bytes()
}

func Run() error {
	if _, err := worker.Load(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	grey, green, orange := color.NRGBA{140, 140, 140, 255}, color.NRGBA{46, 160, 100, 255}, color.NRGBA{235, 145, 40, 255}
	icons := map[string][]byte{"off": icon(grey, false), "ready": icon(green, false), "busy": icon(green, true), "paused": icon(orange, false)}
	systray.Run(func() {
		systray.SetTitle("sparebox")
		head := systray.AddMenuItem("", "")
		head.Disable()
		systray.AddSeparator()
		pause := systray.AddMenuItem("Pause (finish the current job)", "")
		power := systray.AddMenuItem("Turn off now", "")
		systray.AddSeparator()
		quit := systray.AddMenuItem("Hide this icon", "")
		last := ""
		refresh := func() {
			if !worker.Configured() {
				systray.Quit()
				return
			}
			s, kind, text := worker.ReadStatus(), "ready", "Ready to help"
			off, paused := worker.Flag("off"), worker.Flag("paused")
			switch {
			case off || s == nil:
				kind, text = "off", "Off"
			case len(s.Jobs) > 0:
				j := s.Jobs[0]
				kind, text = "busy", fmt.Sprintf("%d running, first one for %d min", len(s.Jobs), int(time.Since(time.Unix(j.Since, 0)).Minutes()))
				if paused {
					text += ", then pause"
				}
			case !s.Connected:
				kind, text = "paused", "Looking for the server"
			case s.Paused != "" || paused:
				kind, text = "paused", "Paused"
				if s.Paused != "" {
					text += ": " + s.Paused
				}
			}
			if now := fmt.Sprint(kind, text, off, paused); now != last {
				last = now
				systray.SetIcon(icons[kind])
				systray.SetTooltip("sparebox: " + text)
				head.SetTitle(text)
				pause.SetTitle(map[bool]string{false: "Pause (finish the current job)", true: "Resume"}[paused])
				power.SetTitle(map[bool]string{false: "Turn off now (stops the current job)", true: "Turn on"}[off])
			}
		}
		go func() {
			t := time.NewTicker(3 * time.Second)
			for {
				refresh()
				select {
				case <-t.C:
				case <-pause.ClickedCh:
					worker.SetFlag("paused", !worker.Flag("paused"))
				case <-power.ClickedCh:
					exec.Command(exe, "worker", map[bool]string{false: "off", true: "on"}[worker.Flag("off")]).Run()
				case <-quit.ClickedCh:
					systray.Quit()
					return
				}
			}
		}()
	}, nil)
	return nil
}
