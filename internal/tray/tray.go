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
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"

	"github.com/PierreEbele/sparebox/internal/window"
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
	say := english
	if window.French() {
		say = french
	}
	var mu sync.Mutex
	var shown *exec.Cmd
	var at time.Time
	open := func() { // a separate process: nothing more is kept in memory once it is closed
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) < 2*time.Second { // a double click
			return
		}
		at = time.Now()
		if shown != nil { // the old window may be hidden: a new one takes its place
			shown.Process.Signal(syscall.SIGTERM)
		}
		shown = nil
		if c := exec.Command(exe, "window"); c.Start() == nil {
			shown = c
			go c.Wait()
		}
	}
	systray.SetOnTapped(open)
	systray.Run(func() {
		systray.SetTitle("sparebox")
		head := systray.AddMenuItem("", "")
		head.Disable()
		systray.AddSeparator()
		show := systray.AddMenuItem(say.open, "")
		pause := systray.AddMenuItem(say.pause, "")
		power := systray.AddMenuItem(say.off, "")
		systray.AddSeparator()
		quit := systray.AddMenuItem(say.hide, "")
		last := ""
		refresh := func() {
			if !worker.Configured() {
				systray.Quit()
				return
			}
			s, kind, text := worker.ReadStatus(), "ready", say.ready
			off, paused := worker.Flag("off"), worker.Flag("paused")
			switch {
			case off || s == nil:
				kind, text = "off", say.isOff
			case len(s.Jobs) > 0:
				kind, text = "busy", fmt.Sprintf(say.busy, len(s.Jobs), int(time.Since(time.Unix(s.Jobs[0].Since, 0)).Minutes()))
				if paused {
					text += say.then
				}
			case !s.Connected:
				kind, text = "paused", say.looking
			case s.Paused != "" || paused:
				kind, text = "paused", say.paused
			}
			if now := fmt.Sprint(kind, text, off, paused); now != last {
				last = now
				systray.SetIcon(icons[kind])
				systray.SetTooltip("sparebox: " + text)
				head.SetTitle(text)
				pause.SetTitle(map[bool]string{false: say.pause, true: say.resume}[paused])
				power.SetTitle(map[bool]string{false: say.off, true: say.on}[off])
			}
		}
		go func() {
			t := time.NewTicker(3 * time.Second)
			for {
				refresh()
				select {
				case <-t.C:
				case <-show.ClickedCh:
					open()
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

type words struct {
	open, pause, resume, off, on, hide, ready, isOff, busy, then, looking, paused string
}

var (
	english = words{"Open", "Pause (finish the current job)", "Resume", "Turn off now (stops the current job)", "Turn on", "Hide this icon",
		"Ready to help", "Off", "%d running, first one for %d min", ", then pause", "Looking for the server", "Paused"}
	french = words{"Ouvrir", "Pause (finit le calcul en cours)", "Reprendre", "Couper maintenant (arrête le calcul en cours)", "Allumer", "Masquer cette icône",
		"Prêt à aider", "Coupé", "%d en cours, le premier depuis %d min", ", puis pause", "Recherche du serveur", "En pause"}
)
