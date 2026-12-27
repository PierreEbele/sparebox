// Package tray shows on the desktop whether this machine is being used.
package tray

import (
	"context"
	"errors"
	"log"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"fyne.io/systray"

	"github.com/PierreEbele/sparebox/internal/window"
	"github.com/PierreEbele/sparebox/internal/worker"
)

// Ask makes the icon show its window. It tells false when there is no icon.
func Ask() bool {
	f, err := os.Open(worker.TrayLock())
	if err != nil {
		return false
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == nil {
		return false // nobody holds it
	}
	b := make([]byte, 20)
	n, _ := f.Read(b)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	return err == nil && pid > 1 && syscall.Kill(pid, syscall.SIGUSR1) == nil
}

func lock() (*os.File, error) {
	f, err := os.OpenFile(worker.TrayLock(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("the icon is already there")
	}
	f.Truncate(0)
	_, err = f.WriteString(strconv.Itoa(os.Getpid()))
	return f, err
}

func Run() error {
	if _, err := worker.Load(); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	l, err := lock()
	if err != nil {
		return err
	}
	defer l.Close()
	say := english
	if window.French() {
		say = french
	}
	watch := window.NewWatcher()
	t := &toggle{wait: 250 * time.Millisecond, run: func(ctx context.Context) {
		if err := window.Run(ctx, watch); err != nil {
			log.Print(err)
		}
	}}
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGUSR1)
	systray.SetOnTapped(t.click)
	systray.Run(func() {
		systray.SetTitle("sparebox")
		show := systray.AddMenuItem(say.open, "")
		pause := systray.AddMenuItem(say.pause, "")
		power := systray.AddMenuItem(say.off, "")
		systray.AddSeparator()
		quit := systray.AddMenuItem(say.hide, "")
		var last struct {
			kind, text   string
			level        int
			paused, live bool
		}
		refresh := func() {
			s, err := watch.Look()
			if err != nil { // sparebox was removed from this machine
				systray.Quit()
				return
			}
			now := last
			now.kind, now.text, now.level, now.paused, now.live = "ready", say.ready, 0, s.ByOwner, s.State != "off" && s.State != "stopped"
			busy := now.live && len(s.Jobs) > 0
			switch {
			case !now.live:
				now.kind, now.text = "off", say.isOff
			case busy:
				now.kind, now.text = "busy", say.busy
				now.level = int(math.Round(levels * min(1, s.UsedCPU()/s.CPUs)))
			case s.State == "looking":
				now.text = say.looking
			case s.State == "paused":
				now.kind, now.text = "paused", say.paused
			}
			if now != last {
				if now.kind != last.kind || now.level != last.level {
					systray.SetIcon(icon(now.kind, now.level))
				}
				last = now
				systray.SetTooltip("sparebox: " + now.text)
				pause.SetTitle(map[bool]string{false: say.pause, true: say.resume}[now.paused])
				power.SetTitle(map[bool]string{false: say.on, true: say.off}[now.live])
			}
		}
		go func() {
			tick := time.NewTicker(window.Every)
			for {
				refresh()
				select {
				case <-tick.C:
				case <-asked:
					t.show()
				case <-show.ClickedCh:
					t.show()
				case <-pause.ClickedCh:
					worker.SetFlag("paused", !last.paused)
				case <-power.ClickedCh:
					exec.Command(exe, "worker", map[bool]string{false: "on", true: "off"}[last.live]).Run()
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
	open, pause, resume, off, on, hide, ready, isOff, busy, looking, paused string
}

var (
	english = words{"See what is running", "Pause (finish the current jobs)", "Resume", "Turn off (stop everything now)", "Turn on", "Hide this icon",
		"your computer is free", "off", "an agent is using your computer, do not turn it off", "looking for the server", "on pause"}
	french = words{"Voir ce qui tourne", "Pause (finir les calculs en cours)", "Reprendre", "Couper (tout arrêter maintenant)", "Allumer", "Masquer cette icône",
		"ton PC est libre", "coupé", "un agent utilise ton PC, ne l'éteins pas", "recherche du serveur", "en pause"}
)
