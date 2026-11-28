package state

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The jobs table round-trips a transcript, lists newest first without the
// output, and answers nil (not an error) for an unknown key.
func TestJobsRoundTrip(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.bytdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i, key := range []string{"a", "b"} {
		err := st.SaveJob(JobRecord{Key: key, Kind: "sync", Started: t0.Add(time.Duration(i) * time.Minute),
			Finished: t0.Add(time.Duration(i)*time.Minute + 5*time.Second), Status: "ok",
			Summary: "sum " + key, Output: "line1\nline2 " + key})
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.Jobs(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Key != "b" || list[0].Output != "" {
		t.Fatalf("Jobs = %+v", list)
	}
	j, err := st.Job("a")
	if err != nil || j == nil || !strings.Contains(j.Output, "line2 a") || j.Status != "ok" {
		t.Fatalf("Job(a) = %+v, %v", j, err)
	}
	if !j.Started.Equal(t0) {
		t.Errorf("started = %v, want %v", j.Started, t0)
	}
	if j, err := st.Job("nope"); j != nil || err != nil {
		t.Errorf("Job(nope) = %v, %v", j, err)
	}

	if got := st.GetInt("ui.n", 7); got != 7 {
		t.Errorf("GetInt default = %d", got)
	}
	_ = st.Set("ui.n", "15")
	if got := st.GetInt("ui.n", 7); got != 15 {
		t.Errorf("GetInt = %d", got)
	}
}
