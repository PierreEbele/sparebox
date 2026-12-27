package hub

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

const maxOutput = 20 << 30

// Gate answers one request from a machine. It is the only thing a machine key can run.
//
//	serve            stay connected: beats in, offers and cancellations out
//	job ID.N         confirm an offer and read the job
//	input ID.N       read its files
//	log ID.N         append to its log
//	output ID.N      send its results
//	done ID.N CODE   close it; cpu=SECONDS and mem=MB may follow
//	ping             check that the key works
//	bye              turned off by its owner: do not count on it, do not wake it
//	rest             stopping with the computer: do not count on it for now
//	leave            revoke this machine's own key
func (s *Store) Gate(name, request string, in io.Reader, out io.Writer) error {
	if _, err := s.Machine(name); err != nil {
		return err
	}
	w := strings.Fields(request)
	if len(w) == 1 && w[0] == "serve" {
		return s.serve(name, in, out)
	}
	if len(w) == 1 && w[0] == "ping" {
		return nil
	}
	if len(w) == 1 && (w[0] == "bye" || w[0] == "rest") {
		return s.Lock(func() error { return proto.WriteFile(s.mpath(name, "bye"), []byte(w[0]), 0o600) })
	}
	if len(w) == 1 && w[0] == "leave" {
		return s.RemoveMachine(name)
	}
	if len(w) < 2 {
		return errors.New("refused")
	}
	id, attempt, ok := ParseID(w[1])
	if !ok {
		return errors.New("refused")
	}
	mine := func(status string) (*proto.Job, error) {
		j, err := s.Get(id)
		if err != nil || j.RunsOn != name || j.Attempt != attempt || j.Status != status {
			return nil, errors.New("not your job")
		}
		return j, nil
	}
	if w[0] == "job" {
		var j *proto.Job
		err := s.Lock(func() (err error) {
			if j, err = mine(proto.Offered); err != nil {
				return err
			}
			j.Status, j.Started = proto.Running, time.Now()
			woken := s.woken(name)
			j.Sent, j.Received, j.Woken, j.CPUSeconds, j.PeakMB = new(int64), new(int64), &woken, nil, nil
			return s.Save(j)
		})
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(j.ForMachine())
	}
	if _, err := mine(proto.Running); err != nil {
		return err
	}
	// moved counts what went through, even when the transfer was cut.
	moved := func(sent, received int64) {
		s.Lock(func() error {
			j, err := mine(proto.Running)
			if err != nil {
				return err
			}
			if j.Sent != nil && j.Received != nil {
				*j.Sent += sent
				*j.Received += received
			}
			return s.Save(j)
		})
	}
	switch w[0] {
	case "input":
		f, err := os.Open(s.Path(id, "input.tar"))
		if err != nil {
			return err
		}
		defer f.Close()
		n, err := io.Copy(out, f)
		moved(n, 0)
		return err
	case "log":
		f, err := os.OpenFile(s.Path(id, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		// One writer at a time: after a cut, the new connection waits for the old one to go.
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return errors.New("log busy")
		}
		size, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, size)
		_, err = io.Copy(f, io.LimitReader(in, proto.MaxLog-size))
		return err
	case "output":
		var fs syscall.Statfs_t
		limit := int64(maxOutput)
		if syscall.Statfs(s.Dir, &fs) == nil {
			limit = min(limit, int64(fs.Bavail)*int64(fs.Bsize)-2<<30)
		}
		f, err := os.CreateTemp(s.Path(id), "output-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		defer f.Close()
		n, err := io.Copy(f, io.LimitReader(in, limit+1))
		moved(0, n)
		if err != nil {
			return err
		}
		if n > limit {
			return errors.New("results too large")
		}
		return s.Lock(func() error {
			if _, err := mine(proto.Running); err != nil {
				return err
			}
			return os.Rename(f.Name(), s.Path(id, "output.tar"))
		})
	case "done":
		if len(w) < 3 {
			return errors.New("refused")
		}
		code, err := strconv.Atoi(w[2])
		if err != nil || code < 0 || code > 255 {
			return errors.New("refused")
		}
		why, _ := io.ReadAll(io.LimitReader(in, 500))
		return s.Lock(func() error {
			j, err := mine(proto.Running)
			if err != nil {
				return err
			}
			measures(j, w[3:])
			if code == proto.CodeUnavailable {
				s.lose(j, proto.Clean(string(why), 300))
			} else {
				end(j, code, proto.Clean(string(why), 300))
				s.record(j)
			}
			return s.Save(j)
		})
	}
	return errors.New("refused")
}

func (s *Store) serve(name string, in io.Reader, out io.Writer) error {
	beats := make(chan proto.Beat)
	stop := make(chan struct{})
	defer s.WakeUp() // this machine may have fallen asleep with jobs in the queue
	defer close(stop)
	go func() {
		defer close(beats)
		sc := bufio.NewScanner(in)
		sc.Buffer(nil, 64<<10)
		for sc.Scan() {
			var b proto.Beat
			if json.Unmarshal(sc.Bytes(), &b) != nil {
				return
			}
			b.Paused, b.Version, b.Arch = proto.Clean(b.Paused, 80), proto.Clean(b.Version, 20), proto.Clean(b.Arch, 20)
			b.Images = slices.DeleteFunc(b.Images, func(i string) bool { return !proto.ImageRE.MatchString(i) })
			select {
			case beats <- b:
			case <-stop:
				return
			}
		}
	}()
	// Only the newest connection of a machine counts.
	me := strconv.Itoa(os.Getpid()) + "-" + NewID()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	last, first := time.Now(), true
	told := map[string]bool{}
	for round := 0; ; {
		select {
		case b, ok := <-beats:
			if !ok {
				return nil
			}
			last = time.Now()
			err := s.Lock(func() error {
				if _, err := s.Machine(name); err != nil {
					return err
				}
				if first {
					if err := proto.WriteFile(s.mpath(name, "session"), []byte(me), 0o600); err != nil {
						return err
					}
				} else if cur, _ := os.ReadFile(s.mpath(name, "session")); string(cur) != me {
					return errors.New("replaced by a newer connection")
				}
				if first {
					s.arrives(name)
				}
				raw, _ := json.Marshal(b)
				if err := proto.WriteFile(s.mpath(name, "beat.json"), raw, 0o600); err != nil {
					return err
				}
				for _, j := range s.Jobs() {
					// Offered to a connection that is gone: the next attempt has another number, so the
					// old offer is worth nothing even if the machine finds it on waking up.
					if first && j.RunsOn == name && j.Status == proto.Offered {
						j.Status, j.RunsOn = proto.Queued, ""
						if err := s.Save(j); err != nil {
							return err
						}
						continue
					}
					// The machine restarted and forgot this job.
					if j.RunsOn == name && j.Status == proto.Running && time.Since(j.Started) > 20*time.Second &&
						!slices.Contains(b.Jobs, fmt.Sprintf("%s.%d", j.ID, j.Attempt)) {
						s.lose(j, "the machine restarted")
						s.Save(j)
					}
				}
				for _, r := range b.Jobs {
					// It still works on something we gave up.
					id, n, ok := ParseID(r)
					if !ok {
						continue
					}
					if j, err := s.Get(id); err != nil || j.RunsOn != name || j.Attempt != n || j.Status == proto.Finished {
						fmt.Fprintln(out, "cancel", r)
					}
				}
				return nil
			})
			if err != nil {
				return err
			}
			if first {
				fmt.Fprintln(out, "hello")
			}
			first = false
		case <-tick.C:
			if time.Since(last) > aliveFor {
				return errors.New("no news from the machine")
			}
			if first {
				continue
			}
			if _, err := os.Stat(s.mpath(name, "machine.json")); err != nil {
				return errors.New("this machine was removed")
			}
			if s.idle() {
				continue
			}
			if round++; round%5 == 0 {
				s.WakeUp()
			}
			var send []string
			err := s.Lock(func() error {
				if cur, _ := os.ReadFile(s.mpath(name, "session")); string(cur) != me {
					return errors.New("replaced by a newer connection")
				}
				s.Sweep()
				for _, j := range s.Jobs() {
					ref := fmt.Sprintf("%s.%d", j.ID, j.Attempt)
					if j.RunsOn == name && j.Status == proto.Running && j.Cancel && !told[ref] {
						told[ref] = true
						send = append(send, "cancel "+ref)
					}
				}
				if j := s.Next(name); j != nil {
					j.Status, j.RunsOn, j.Offered, j.Started = proto.Offered, name, time.Now(), time.Now()
					j.Attempt++
					if err := s.Save(j); err != nil {
						return err
					}
					send = append(send, fmt.Sprintf("offer %s.%d", j.ID, j.Attempt))
				}
				return nil
			})
			for _, l := range send {
				if _, err := fmt.Fprintln(out, l); err != nil {
					return err
				}
			}
			if err != nil {
				return err
			}
		}
	}
}

// idle avoids taking the lock every second when there is nothing to do.
func (s *Store) idle() bool {
	d, err := os.Open(filepath.Join(s.Dir, "jobs"))
	if err != nil {
		return true
	}
	defer d.Close()
	n, _ := d.Readdirnames(1)
	return len(n) == 0
}

// measures keeps what a machine says that a job used, when it is possible. It could not use more than
// it was given. Anything else is left out, including what a later version may add.
func measures(j *proto.Job, words []string) {
	for _, w := range words {
		k, v, _ := strings.Cut(w, "=")
		switch k {
		case "cpu":
			most := j.CPUs*time.Since(j.Started).Seconds()*1.05 + 2
			if x, err := strconv.ParseFloat(v, 64); err == nil && x >= 0 && x <= most {
				j.CPUSeconds = &x
			}
		case "mem":
			if x, err := strconv.ParseInt(v, 10, 64); err == nil && x > 0 && x <= j.MemoryMB+16 {
				j.PeakMB = &x
			}
		}
	}
}
