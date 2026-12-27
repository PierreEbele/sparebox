package hub

import (
	"testing"

	"github.com/PierreEbele/sparebox/internal/proto"
)

func TestThirdPartyNeedsAgreement(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", proto.Beat{CPUs: 4, MemoryMB: 4000})
	if err := s.SetThirdParty("vm", "on"); err != nil {
		t.Fatal(err)
	}
	job(t, s, nil)
	job(t, s, func(j *proto.Job) { j.Machine = "vm" })
	if next(s, "vm") != "" {
		t.Error("nobody agreed, and naming the machine is not an agreement")
	}
	if yes := job(t, s, func(j *proto.Job) { j.ThirdParty = true }); next(s, "vm") != yes {
		t.Error("this one is allowed")
	}
}

// The hub decides, whatever the job was told when it was sent.
func TestThirdPartyThatAsks(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", proto.Beat{CPUs: 4, MemoryMB: 4000})
	if err := s.SetThirdParty("vm", "ask"); err != nil {
		t.Fatal(err)
	}
	job(t, s, func(j *proto.Job) { j.ThirdParty = true })
	job(t, s, func(j *proto.Job) { j.Agreed = true })
	if next(s, "vm") != "" {
		t.Error("the defaults, or half an agreement, were enough")
	}
	if yes := job(t, s, func(j *proto.Job) { j.ThirdParty, j.Agreed = true, true }); next(s, "vm") != yes {
		t.Error("this one is allowed")
	}
}
