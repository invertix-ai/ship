package cloudhypervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

// fakeSysCPU writes a sysfs tree with 4 cores of 2 threads (cpu i and i+4 are siblings).
func fakeSysCPU(t *testing.T) string {
	dir := t.TempDir()
	for i := 0; i < 8; i++ {
		top := filepath.Join(dir, "cpu"+strconv.Itoa(i), "topology")
		if err := os.MkdirAll(top, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(top, "physical_package_id"), []byte("0\n"), 0o644)
		os.WriteFile(filepath.Join(top, "core_id"), []byte(strconv.Itoa(i%4)+"\n"), 0o644)
	}
	return dir
}

func TestReadAndPickCores(t *testing.T) {
	cores := readCores(fakeSysCPU(t))
	want := []hostCore{{"0:0", []int{0, 4}}, {"0:1", []int{1, 5}}, {"0:2", []int{2, 6}}, {"0:3", []int{3, 7}}}
	if !reflect.DeepEqual(cores, want) {
		t.Fatalf("cores = %v", cores)
	}
	// Reserve 2 threads (core 0) for the host; core 1 is used.
	aff, err := pickCores(cores, 2, 2, map[int]bool{5: true})
	if err != nil || !reflect.DeepEqual(aff, [][]int{{2, 6}, {3, 7}}) {
		t.Fatalf("aff = %v, %v", aff, err)
	}
	if _, err := pickCores(cores, 2, 3, map[int]bool{5: true}); err == nil {
		t.Fatal("expected no capacity")
	}
	if n := freeCores(cores, 2, map[int]bool{5: true}); n != 2 {
		t.Fatalf("free = %d", n)
	}
	if got := affinityArg([][]int{{2, 6}, {3, 7}}); got != "affinity=[0@[2,6],1@[3,7]]" {
		t.Fatalf("arg = %s", got)
	}
}

func TestRewriteLiveConfigAffinity(t *testing.T) {
	raw := []byte(`{"cpus":{"boot_vcpus":2,"affinity":[{"vcpu":0,"host_cpus":[9]}]},"disks":[{"path":"a"},{"path":"b"}],"memory":{"mergeable":true}}`)
	out, err := rewriteLiveConfig(raw, liveTargets{Disk: "d", ConfigImg: "c", Affinity: [][]int{{2, 6}, {3, 7}}})
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	json.Unmarshal(out, &c)
	aff := c["cpus"].(map[string]any)["affinity"].([]any)
	if len(aff) != 2 || aff[1].(map[string]any)["vcpu"].(float64) != 1 {
		t.Fatalf("affinity = %v", aff)
	}
	out, _ = rewriteLiveConfig(raw, liveTargets{Disk: "d", ConfigImg: "c"})
	json.Unmarshal(out, &c)
	if c["cpus"].(map[string]any)["affinity"] != nil {
		t.Fatal("source pinning kept")
	}
}
