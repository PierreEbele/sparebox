package hub

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/PierreEbele/sparebox/internal/proto"
)

func heard(s *Store, name string, ago time.Duration) {
	t := time.Now().Add(-ago)
	os.Chtimes(s.mpath(name, "beat.json"), t, t)
}

// A machine that froze a moment ago still counts as alive, but an offer would be lost.
func TestNoOfferToASilentMachine(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", roomy)
	id := job(t, s, nil)
	if heard(s, "vm", 20*time.Second); next(s, "vm") != "" {
		t.Error("offered to a machine that said nothing for 20 s")
	}
	if heard(s, "vm", 6*time.Second); next(s, "vm") != id {
		t.Error("not offered to a machine that answers")
	}
	machine(t, s, "zz", roomy)
	if heard(s, "vm", 20*time.Second); next(s, "zz") != id {
		t.Error("the job should go to the other machine")
	}
}

// Only a machine that answers, and does not take the job, is set aside.
func TestLostOffer(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", roomy)
	for _, frozen := range []bool{true, false} {
		id := job(t, s, func(j *proto.Job) {
			j.Status, j.RunsOn, j.Attempt, j.Offered = proto.Offered, "vm", 1, time.Now().Add(-offerFor-time.Second)
		})
		if heard(s, "vm", 0); frozen {
			heard(s, "vm", offerFor+3*time.Second)
		}
		s.Sweep()
		j, _ := s.Get(id)
		if j.Status != proto.Queued || j.Skip["vm"].IsZero() != frozen {
			t.Errorf("frozen %v: %s, set aside until %v", frozen, j.Status, j.Skip["vm"])
		}
		j.Cancel = true
		s.Save(j)
	}
}

// The offer went to a connection that died with the machine asleep. The new one gets it at once.
func TestOfferAfterReconnection(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", roomy)
	id := job(t, s, func(j *proto.Job) {
		j.Status, j.RunsOn, j.Attempt, j.Offered = proto.Offered, "vm", 1, time.Now()
	})
	busy := start(t, s, job(t, s, nil), "vm")
	ir, iw := io.Pipe()
	or, ow := io.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- s.serve("vm", ir, ow); ow.Close() }()
	b := roomy
	b.MaxMinutes, b.FreeMB, b.Jobs = 720, 1<<20, []string{busy}
	json.NewEncoder(iw).Encode(b)
	lines := make(chan string, 10)
	go func() {
		for sc := bufio.NewScanner(or); sc.Scan(); {
			lines <- sc.Text()
		}
	}()
	var got string
	for late := time.After(5 * time.Second); got == ""; {
		select {
		case l := <-lines:
			if l != "hello" {
				got = l
			}
		case <-late:
			got = "nothing"
		}
	}
	if got != "offer "+id+".2" {
		t.Error("got:", got)
	}
	// The machine wakes up with the old offer in hand: it must not run the job twice.
	if s.Gate("vm", "job "+id+".1", nil, io.Discard) == nil {
		t.Error("the old offer still works")
	}
	if err := s.Gate("vm", "job "+id+".2", nil, io.Discard); err != nil {
		t.Error(err)
	}
	if j, _ := s.Get(busy[:len(busy)-2]); j.Status != proto.Running {
		t.Error("the job already running was touched:", j.Status)
	}
	iw.Close()
	<-ended
}
