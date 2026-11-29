package cloudhypervisor

import (
	"testing"
	"time"
)

func TestParseProcStat(t *testing.T) {
	// pid (comm with ") x" inside) state ppid ... utime=1234 stime=66
	s := "4242 (cloud hyper) x) S 1 4242 4242 0 -1 4194560 100 0 0 0 1234 66 0 0 20 0 9 0 100 1000 10 18446744073709551615"
	got, err := parseProcStat(s)
	if err != nil {
		t.Fatal(err)
	}
	if got != 13*time.Second {
		t.Fatalf("got %s want 13s", got)
	}
	if _, err := parseProcStat("garbage"); err == nil {
		t.Fatal("garbage parsed")
	}
}
