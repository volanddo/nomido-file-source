package nomidostore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "nomidocloud")
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func job(id string, kind JobKind, version string, next time.Time) Job {
	return Job{ResourceID: id, SpaceRootID: "sp", Version: version, Kind: kind, NextAttempt: next}
}

func TestEnqueueReplaceAndNoop(t *testing.T) {
	s, _ := openTemp(t)
	q := s.Queue()
	now := time.Now().Add(-time.Minute)
	if err := q.Enqueue(job("a", JobOCR, "v1", now)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := q.Next(time.Now()); !ok {
		t.Fatal("expected a job")
	}
	// same version: no-op, job stays running
	if err := q.Enqueue(job("a", JobOCR, "v1", now)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := q.Next(time.Now()); ok {
		t.Fatal("same version must not reset the running job")
	}
	// other version: replaced and pending
	if err := q.Enqueue(job("a", JobOCR, "v2", now)); err != nil {
		t.Fatal(err)
	}
	j, ok, _ := q.Next(time.Now())
	if !ok || j.Version != "v2" || j.Attempts != 0 {
		t.Fatalf("unexpected job %+v ok=%v", j, ok)
	}
	if n, _ := q.Len(); n != 1 {
		t.Fatalf("len = %d", n)
	}
}

func TestNextOrdering(t *testing.T) {
	s, _ := openTemp(t)
	q := s.Queue()
	base := time.Now().Add(-time.Hour)
	_ = q.Enqueue(job("late", JobEmbed, "v", base.Add(10*time.Minute)))
	_ = q.Enqueue(job("early", JobEmbed, "v", base))
	_ = q.Enqueue(job("future", JobEmbed, "v", time.Now().Add(time.Hour)))
	j, ok, _ := q.Next(time.Now())
	if !ok || j.ResourceID != "early" {
		t.Fatalf("got %+v", j)
	}
	j, ok, _ = q.Next(time.Now())
	if !ok || j.ResourceID != "late" {
		t.Fatalf("got %+v", j)
	}
	if _, ok, _ = q.Next(time.Now()); ok {
		t.Fatal("future job must not be returned")
	}
}

func TestDoneStaleVersionKeepsJob(t *testing.T) {
	s, _ := openTemp(t)
	q := s.Queue()
	_ = q.Enqueue(job("a", JobImage, "v2", time.Now().Add(-time.Second)))
	if err := q.Done("a", JobImage, "v1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Len(); n != 1 {
		t.Fatalf("stale Done removed the job, len=%d", n)
	}
	if err := q.Done("a", JobImage, "v2"); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Len(); n != 0 {
		t.Fatalf("len = %d", n)
	}
}

func TestRetryAndBackoff(t *testing.T) {
	cases := []struct {
		attempts int
		after    time.Duration
		want     time.Duration
	}{
		{0, 0, 5 * time.Second},
		{3, 0, 40 * time.Second},
		{20, 0, time.Hour},
		{3, 7 * time.Second, 7 * time.Second},
	}
	for _, c := range cases {
		if got := Backoff(c.attempts, c.after); got != c.want {
			t.Errorf("Backoff(%d,%v)=%v want %v", c.attempts, c.after, got, c.want)
		}
	}
	s, _ := openTemp(t)
	q := s.Queue()
	_ = q.Enqueue(job("a", JobVideo, "v", time.Now().Add(-time.Second)))
	_, _, _ = q.Next(time.Now())
	if err := q.Retry("a", JobVideo, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := q.Next(time.Now()); ok {
		t.Fatal("retried job must wait")
	}
	j, ok, _ := q.Next(time.Now().Add(2 * time.Hour))
	if !ok || j.Attempts != 1 {
		t.Fatalf("got %+v ok=%v", j, ok)
	}
}

func TestQueueRestart(t *testing.T) {
	s, dir := openTemp(t)
	_ = s.Queue().Enqueue(job("a", JobOCR, "v", time.Now().Add(-time.Second)))
	if _, ok, _ := s.Queue().Next(time.Now()); !ok {
		t.Fatal("expected job")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	n, err := s2.Queue().RecoverRunning()
	if err != nil || n != 1 {
		t.Fatalf("recover = %d, %v", n, err)
	}
	j, ok, _ := s2.Queue().Next(time.Now())
	if !ok || j.ResourceID != "a" {
		t.Fatalf("job not pending after recovery: %+v", j)
	}
}

func TestDropAndDropResource(t *testing.T) {
	s, _ := openTemp(t)
	q := s.Queue()
	past := time.Now().Add(-time.Second)
	_ = q.Enqueue(job("a", JobOCR, "v", past))
	_ = q.Enqueue(job("a", JobEmbed, "v", past))
	_ = q.Enqueue(job("ab", JobEmbed, "v", past))
	if err := q.Drop("a", JobOCR); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Len(); n != 2 {
		t.Fatalf("len = %d", n)
	}
	if err := q.DropResource("a"); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Len(); n != 1 {
		t.Fatalf("DropResource must keep other resources, len = %d", n)
	}
}

func TestTexts(t *testing.T) {
	s, _ := openTemp(t)
	tx := s.Texts()
	_ = tx.Put("a", TextEntry{Version: "v", Text: "hello", Source: "local", SpaceRootID: "s1"})
	_ = tx.Put("b", TextEntry{Version: "v", Text: "world", Source: "ocr", SpaceRootID: "s1"})
	_ = tx.Put("c", TextEntry{Version: "v", Text: "x", Source: "local", SpaceRootID: "s2"})
	e, ok, err := tx.Get("a")
	if err != nil || !ok || e.Text != "hello" {
		t.Fatalf("get: %+v %v %v", e, ok, err)
	}
	seen := 0
	if err := tx.ForEach(func(string, TextEntry) error { seen++; return nil }); err != nil || seen != 3 {
		t.Fatalf("foreach seen=%d err=%v", seen, err)
	}
	if err := tx.Delete("c"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := tx.Get("c"); ok {
		t.Fatal("c should be deleted")
	}
	n, err := tx.DeleteSpace("s1")
	if err != nil || n != 2 {
		t.Fatalf("DeleteSpace = %d, %v", n, err)
	}
	if _, ok, _ := tx.Get("a"); ok {
		t.Fatal("a should be deleted")
	}
}

func TestState(t *testing.T) {
	s, _ := openTemp(t)
	if _, ok, _ := s.GetState("k"); ok {
		t.Fatal("unexpected state")
	}
	if err := s.PutState("k", "v"); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := s.GetState("k"); !ok || v != "v" {
		t.Fatalf("got %q %v", v, ok)
	}
}

func TestPerms(t *testing.T) {
	_, dir := openTemp(t)
	di, err := os.Stat(dir)
	if err != nil || di.Mode().Perm() != 0o700 {
		t.Fatalf("dir perm %v err %v", di.Mode().Perm(), err)
	}
	fi, err := os.Stat(filepath.Join(dir, "nomidocloud.db"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("db perm %v err %v", fi.Mode().Perm(), err)
	}
}

func TestVersionGuardedDropAndRetry(t *testing.T) {
	for _, retry := range []bool{false, true} {
		s, _ := openTemp(t)
		q := s.Queue()
		past := time.Now().Add(-time.Minute)
		_ = q.Enqueue(job("a", JobOCR, "v1", past))
		if _, ok, _ := q.Next(time.Now()); !ok {
			t.Fatal("expected v1")
		}
		_ = q.Enqueue(job("a", JobOCR, "v2", past))
		var err error
		if retry {
			err = q.RetryVersion("a", JobOCR, "v1", time.Minute)
		} else {
			err = q.DropVersion("a", JobOCR, "v1")
		}
		if err != nil {
			t.Fatal(err)
		}
		j, ok, _ := q.Next(time.Now())
		if !ok || j.Version != "v2" || j.Attempts != 0 {
			t.Fatalf("retry=%v: v2 must stay pending with 0 attempts, got %+v ok=%v", retry, j, ok)
		}
	}
}

func TestNextNeverReturnsRunningTwice(t *testing.T) {
	s, _ := openTemp(t)
	q := s.Queue()
	past := time.Now().Add(-time.Minute)
	for _, id := range []string{"x", "y", "z"} {
		_ = q.Enqueue(job(id, JobEmbed, "v", past))
	}
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		j, ok, _ := q.Next(time.Now())
		if !ok || seen[j.ResourceID] {
			t.Fatalf("round %d: %+v ok=%v", i, j, ok)
		}
		seen[j.ResourceID] = true
	}
	if _, ok, _ := q.Next(time.Now()); ok {
		t.Fatal("running jobs must not be returned")
	}
	if n, err := q.RecoverRunning(); err != nil || n != 3 {
		t.Fatalf("recover = %d %v", n, err)
	}
	if _, ok, _ := q.Next(time.Now()); !ok {
		t.Fatal("recovered job must be due again")
	}
}

func TestDirs(t *testing.T) {
	if Dir("/d") != "/d/nomidocloud" || TempDir("/d") != "/d/nomidocloud/tmp" {
		t.Fatal("unexpected dirs")
	}
}
