package vecindex

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

const testDim = 8

func openTest(t *testing.T) (*Index, *bolt.DB, string) {
	t.Helper()
	dir := t.TempDir()
	db, err := bolt.Open(filepath.Join(dir, "x.db"), 0o600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	vdir := filepath.Join(dir, "vec")
	ix, err := Open(vdir, db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ix.Close() })
	return ix, db, vdir
}

func basis(i int) []float32 {
	v := make([]float32, testDim)
	v[i%testDim] = 1
	return v
}

func randUnit(r *rand.Rand, dim int) []float32 {
	v := make([]float32, dim)
	var n float64
	for i := range v {
		v[i] = float32(r.NormFloat64())
		n += float64(v[i]) * float64(v[i])
	}
	for i := range v {
		v[i] /= float32(math.Sqrt(n))
	}
	return v
}

func ids(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.ResourceID
	}
	return out
}

func allSpaces(s ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range s {
		m[x] = true
	}
	return m
}

func TestPutSearchBestPassagePerResource(t *testing.T) {
	ix, _, _ := openTest(t)
	err := ix.Put("m", testDim, "r1", "s1", "v1", []Entry{
		{Vector: basis(0), Start: 0, End: 10, TMs: -1},
		{Vector: basis(1), Start: 10, End: 20, TMs: -1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Put("m", testDim, "r2", "s1", "v1", []Entry{{Vector: basis(2), Start: -1, End: -1, TMs: 4000}}); err != nil {
		t.Fatal(err)
	}
	q := []float32{0.2, 1, 0, 0, 0, 0, 0, 0}
	hits, err := ix.Search("m", q, allSpaces("s1"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].ResourceID != "r1" || hits[0].Start != 10 || hits[0].End != 20 {
		t.Fatalf("unexpected hits %+v", hits)
	}
	if hits[1].ResourceID != "r2" || hits[1].TMs != 4000 || hits[1].Start != -1 {
		t.Fatalf("unexpected second hit %+v", hits[1])
	}
	if v, ok, _ := ix.Version("m", "r1"); !ok || v != "v1" {
		t.Fatalf("version %q %v", v, ok)
	}
	if hits, _ := ix.Search("m", q, allSpaces("s1"), 1); len(hits) != 1 {
		t.Fatalf("k=1 gave %d hits", len(hits))
	}
}

func TestSpaceFilter(t *testing.T) {
	ix, _, _ := openTest(t)
	_ = ix.Put("m", testDim, "a", "s1", "v", []Entry{{Vector: basis(0)}})
	_ = ix.Put("m", testDim, "b", "s2", "v", []Entry{{Vector: basis(0)}})
	hits, _ := ix.Search("m", basis(0), allSpaces("s2"), 5)
	if len(hits) != 1 || hits[0].ResourceID != "b" || hits[0].SpaceRootID != "s2" {
		t.Fatalf("hits %+v", hits)
	}
	if hits, _ := ix.Search("m", basis(0), allSpaces(), 5); len(hits) != 0 {
		t.Fatalf("empty filter gave %+v", hits)
	}
}

func TestModelsKeptApart(t *testing.T) {
	ix, _, _ := openTest(t)
	_ = ix.Put("m1", testDim, "a", "s", "v", []Entry{{Vector: basis(0)}})
	_ = ix.Put("m2", 4, "b", "s", "v", []Entry{{Vector: []float32{1, 0, 0, 0}}})
	hits, _ := ix.Search("m1", basis(0), allSpaces("s"), 5)
	if len(hits) != 1 || hits[0].ResourceID != "a" {
		t.Fatalf("m1 hits %+v", hits)
	}
	hits, _ = ix.Search("m2", []float32{1, 0, 0, 0}, allSpaces("s"), 5)
	if len(hits) != 1 || hits[0].ResourceID != "b" {
		t.Fatalf("m2 hits %+v", hits)
	}
	models, _ := ix.Models()
	sort.Strings(models)
	if fmt.Sprint(models) != "[m1 m2]" {
		t.Fatalf("models %v", models)
	}
	if hits, err := ix.Search("nope", basis(0), allSpaces("s"), 5); err != nil || hits != nil {
		t.Fatalf("unknown model: %v %v", hits, err)
	}
}

func TestReplaceOnPut(t *testing.T) {
	ix, _, _ := openTest(t)
	_ = ix.Put("m", testDim, "a", "s", "v1", []Entry{{Vector: basis(0)}})
	_ = ix.Put("m", testDim, "a", "s", "v2", []Entry{{Vector: basis(1)}})
	hits, _ := ix.Search("m", basis(0), allSpaces("s"), 5)
	if len(hits) != 1 || hits[0].Score > 0.01 {
		t.Fatalf("old vector still matches: %+v", hits)
	}
	if v, _, _ := ix.Version("m", "a"); v != "v2" {
		t.Fatalf("version %q", v)
	}
	rids, _ := ix.ResourceIDs("m")
	if len(rids) != 1 {
		t.Fatalf("resource ids %v", rids)
	}
}

func TestDeleteDeleteSpaceDropModel(t *testing.T) {
	ix, _, vdir := openTest(t)
	for _, m := range []string{"m1", "m2"} {
		_ = ix.Put(m, testDim, "a", "s1", "v", []Entry{{Vector: basis(0)}})
		_ = ix.Put(m, testDim, "b", "s1", "v", []Entry{{Vector: basis(0)}})
		_ = ix.Put(m, testDim, "c", "s2", "v", []Entry{{Vector: basis(0)}})
	}
	if err := ix.Delete("a"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"m1", "m2"} {
		if _, ok, _ := ix.Version(m, "a"); ok {
			t.Fatalf("a still in %s", m)
		}
	}
	n, err := ix.DeleteSpace("s1")
	if err != nil || n != 1 {
		t.Fatalf("DeleteSpace = %d, %v", n, err)
	}
	hits, _ := ix.Search("m1", basis(0), allSpaces("s1", "s2"), 5)
	if len(hits) != 1 || hits[0].ResourceID != "c" {
		t.Fatalf("hits %+v", hits)
	}
	if err := ix.DropModel("m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(vdir, "m1.0.vec")); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
	if hits, err := ix.Search("m1", basis(0), allSpaces("s2"), 5); err != nil || len(hits) != 0 {
		t.Fatalf("dropped model: %v %v", hits, err)
	}
	if hits, _ := ix.Search("m2", basis(0), allSpaces("s2"), 5); len(hits) != 1 {
		t.Fatalf("m2 lost: %+v", hits)
	}
}

func TestReopenKeepsHits(t *testing.T) {
	ix, db, vdir := openTest(t)
	_ = ix.Put("m", testDim, "a", "s", "v1", []Entry{{Vector: basis(0), Start: 3, End: 9, TMs: -1}})
	_ = ix.Put("m", testDim, "b", "s", "v1", []Entry{{Vector: basis(1)}})
	_ = ix.Put("m", testDim, "b", "s", "v2", []Entry{{Vector: basis(2)}})
	want, _ := ix.Search("m", basis(0), allSpaces("s"), 5)
	if err := ix.Close(); err != nil {
		t.Fatal(err)
	}
	ix2, err := Open(vdir, db)
	if err != nil {
		t.Fatal(err)
	}
	defer ix2.Close()
	got, _ := ix2.Search("m", basis(0), allSpaces("s"), 5)
	if fmt.Sprint(got) != fmt.Sprint(want) || len(got) != 2 || got[0].Start != 3 {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if v, _, _ := ix2.Version("m", "b"); v != "v2" {
		t.Fatalf("version %q", v)
	}
}

func TestCompactionKeepsResults(t *testing.T) {
	ix, _, vdir := openTest(t)
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 10; i++ {
		if err := ix.Put("m", testDim, fmt.Sprintf("r%d", i), "s", "v", []Entry{{Vector: randUnit(r, testDim), Start: i, End: i + 1, TMs: -1}}); err != nil {
			t.Fatal(err)
		}
	}
	q := randUnit(r, testDim)
	before, _ := ix.Search("m", q, allSpaces("s"), 100)
	rs := int64(4 + testDim)
	path := filepath.Join(vdir, "m.0.vec")
	if st, _ := os.Stat(path); st.Size() != 10*rs {
		t.Fatalf("size %d", st.Size())
	}
	for i := 0; i < 4; i++ { // 40 % tombstones triggers compaction
		if err := ix.Delete(fmt.Sprintf("r%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("old generation not removed: %v", err)
	}
	if st, err := os.Stat(filepath.Join(vdir, "m.1.vec")); err != nil || st.Size() != 6*rs {
		t.Fatalf("not compacted: %v %v", st, err)
	}
	after, _ := ix.Search("m", q, allSpaces("s"), 100)
	var wantHits []Hit
	for _, h := range before {
		if h.ResourceID >= "r4" {
			wantHits = append(wantHits, h)
		}
	}
	if fmt.Sprint(after) != fmt.Sprint(wantHits) || len(after) != 6 {
		t.Fatalf("after %+v want %+v", after, wantHits)
	}
}

func TestDimMismatch(t *testing.T) {
	ix, _, _ := openTest(t)
	_ = ix.Put("m", testDim, "a", "s", "v", []Entry{{Vector: basis(0)}})
	if err := ix.Put("m", 4, "b", "s", "v", []Entry{{Vector: []float32{1, 0, 0, 0}}}); !errors.Is(err, ErrDimMismatch) {
		t.Fatalf("put dim: %v", err)
	}
	if err := ix.Put("m", testDim, "b", "s", "v", []Entry{{Vector: []float32{1}}}); !errors.Is(err, ErrDimMismatch) {
		t.Fatalf("entry dim: %v", err)
	}
	if _, err := ix.Search("m", []float32{1, 0}, allSpaces("s"), 3); !errors.Is(err, ErrDimMismatch) {
		t.Fatalf("search dim: %v", err)
	}
}

func TestInt8AgreesWithFloat32(t *testing.T) {
	ix, _, _ := openTest(t)
	const dim, n, queries = 384, 200, 100
	r := rand.New(rand.NewSource(42))
	vecs := make([][]float32, n)
	for i := range vecs {
		vecs[i] = randUnit(r, dim)
		if err := ix.Put("m", dim, fmt.Sprintf("r%03d", i), "s", "v", []Entry{{Vector: vecs[i]}}); err != nil {
			t.Fatal(err)
		}
	}
	agree := 0
	for qi := 0; qi < queries; qi++ {
		q := randUnit(r, dim)
		bestI, bestS := -1, float32(-2)
		for i, v := range vecs {
			var s float32
			for j := range v {
				s += v[j] * q[j]
			}
			if s > bestS {
				bestI, bestS = i, s
			}
		}
		hits, err := ix.Search("m", q, allSpaces("s"), 1)
		if err != nil || len(hits) != 1 {
			t.Fatalf("search: %v %v", hits, err)
		}
		if hits[0].ResourceID == fmt.Sprintf("r%03d", bestI) {
			agree++
		}
	}
	if agree < 95 {
		t.Fatalf("top-1 agreement %d/%d", agree, queries)
	}
}

func TestPerms(t *testing.T) {
	ix, _, vdir := openTest(t)
	_ = ix.Put("m", testDim, "a", "s", "v", []Entry{{Vector: basis(0)}})
	st, err := os.Stat(filepath.Join(vdir, "m.0.vec"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode().Perm())
	}
	if d, _ := os.Stat(vdir); d.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", d.Mode().Perm())
	}
}

func TestConcurrentSearchDuringPut(t *testing.T) {
	ix, _, _ := openTest(t)
	_ = ix.Put("m", testDim, "seed", "s", "v", []Entry{{Vector: basis(0)}})
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := ix.Search("m", basis(0), allSpaces("s"), 3); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		if err := ix.Put("m", testDim, fmt.Sprintf("r%d", i%20), "s", "v", []Entry{{Vector: basis(i)}}); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	wg.Wait()
}

func TestInterruptedCompactionLeftoverRemoved(t *testing.T) {
	ix, db, vdir := openTest(t)
	r := rand.New(rand.NewSource(3))
	for i := 0; i < 5; i++ {
		if err := ix.Put("m", testDim, fmt.Sprintf("r%d", i), "s", "v", []Entry{{Vector: randUnit(r, testDim)}}); err != nil {
			t.Fatal(err)
		}
	}
	q := randUnit(r, testDim)
	want, _ := ix.Search("m", q, allSpaces("s"), 10)
	if err := ix.Close(); err != nil {
		t.Fatal(err)
	}
	// A crash after writing the next generation but before the bbolt commit.
	leftover := filepath.Join(vdir, "m.1.vec")
	if err := os.WriteFile(leftover, []byte("garbage-from-interrupted-compaction"), 0o600); err != nil {
		t.Fatal(err)
	}
	ix2, err := Open(vdir, db)
	if err != nil {
		t.Fatal(err)
	}
	defer ix2.Close()
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover not removed: %v", err)
	}
	got, _ := ix2.Search("m", q, allSpaces("s"), 10)
	if len(got) != 5 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestReopenAfterCompaction(t *testing.T) {
	ix, db, vdir := openTest(t)
	r := rand.New(rand.NewSource(5))
	for i := 0; i < 10; i++ {
		_ = ix.Put("m", testDim, fmt.Sprintf("r%d", i), "s", "v", []Entry{{Vector: randUnit(r, testDim)}})
	}
	for i := 0; i < 5; i++ {
		_ = ix.Delete(fmt.Sprintf("r%d", i))
	}
	q := randUnit(r, testDim)
	want, _ := ix.Search("m", q, allSpaces("s"), 10)
	_ = ix.Close()
	ix2, err := Open(vdir, db)
	if err != nil {
		t.Fatal(err)
	}
	defer ix2.Close()
	got, _ := ix2.Search("m", q, allSpaces("s"), 10)
	if len(got) != 5 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}
