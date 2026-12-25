// Package rate měří rychlost za posledních pár sekund.
package rate

import (
	"sync"
	"time"
)

type Meter struct {
	mu sync.Mutex
	at [6]int64
	b  [6]int64
}

func (r *Meter) Add(n int) {
	s := time.Now().Unix()
	r.mu.Lock()
	if i := s % 6; r.at[i] == s {
		r.b[i] += int64(n)
	} else {
		r.at[i], r.b[i] = s, int64(n)
	}
	r.mu.Unlock()
}

// PerSec počítá z celých uplynulých sekund.
func (r *Meter) PerSec() int64 {
	now := time.Now().Unix()
	r.mu.Lock()
	defer r.mu.Unlock()
	var sum, first int64
	for i := range r.at {
		if age := now - r.at[i]; age >= 1 && age <= 4 {
			sum += r.b[i]
			first = max(first, age)
		}
	}
	if first == 0 {
		return 0
	}
	return sum / first
}
