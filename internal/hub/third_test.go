package hub

import (
	"testing"

	"github.com/PierreEbele/sparebox/internal/proto"
)

func TestThirdPartyNeedsAgreement(t *testing.T) {
	s := setup(t)
	machine(t, s, "vm", proto.Beat{CPUs: 4, MemoryMB: 4000})
	if err := s.SetThirdParty("vm", true); err != nil {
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
