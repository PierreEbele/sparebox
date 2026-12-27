package worker

import (
	"os"
	"strconv"
	"strings"
)

// load measures how much of the processor the owner uses, boxes left out.
type load struct {
	busy, total float64
	boxes       map[string]float64
	avg         float64
	high        bool
}

func cpuTimes() (busy, total float64) {
	b, _ := os.ReadFile("/proc/stat")
	l, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(l)
	for i, v := range f[min(1, len(f)):] {
		if i > 7 { // guest time is already counted
			break
		}
		n, _ := strconv.ParseFloat(v, 64)
		total += n
		if i != 3 && i != 4 {
			busy += n
		}
	}
	return busy / 100, total / 100
}

func boxSeconds(cg string) float64 {
	b, _ := os.ReadFile(cg + "/cpu.stat")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "usage_usec "); ok {
			n, _ := strconv.ParseFloat(v, 64)
			return n / 1e6
		}
	}
	return 0
}

// over tells whether the owner needs the machine. It takes about 20 seconds to change its mind.
func (l *load) over(cgroups []string, limit int) bool {
	busy, total := cpuTimes()
	now := map[string]float64{}
	var ours float64
	for _, c := range cgroups {
		if c != "" {
			now[c] = boxSeconds(c)
			if old, ok := l.boxes[c]; ok {
				ours += now[c] - old
			}
		}
	}
	if d := total - l.total; l.total > 0 && d > 0 {
		use := min(max((busy-l.busy-ours)/d*100, 0), 100)
		l.avg += (use - l.avg) * 0.25
	}
	l.busy, l.total, l.boxes = busy, total, now
	if l.high {
		l.high = l.avg > float64(limit)*0.8
	} else {
		l.high = l.avg > float64(limit)
	}
	return l.high
}
