package vecindex

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"sync"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/sys/unix"
)

// quantize writes scale (float32 LE) followed by the int8 vector into dst
// (len 4+len(v)); scale = max|x|/127.
func quantize(v []float32, dst []byte) {
	var maxAbs float32
	for _, x := range v {
		if a := float32(math.Abs(float64(x))); a > maxAbs {
			maxAbs = a
		}
	}
	scale := maxAbs / 127
	binary.LittleEndian.PutUint32(dst[:4], math.Float32bits(scale))
	for i, x := range v {
		var q int8
		if scale > 0 {
			q = int8(math.Round(float64(x / scale)))
		}
		dst[4+i] = byte(q)
	}
}

// unmap releases the current mapping.
func (m *model) unmap() error {
	if m.data == nil {
		return nil
	}
	err := unix.Munmap(m.data)
	m.data = nil
	return err
}

// remap maps the whole file read-only; callers hold the write lock.
func (m *model) remap() error {
	if err := m.unmap(); err != nil {
		return fmt.Errorf("vecindex: munmap: %w", err)
	}
	size := len(m.recs) * m.recSize()
	if size == 0 {
		return nil
	}
	data, err := unix.Mmap(int(m.f.Fd()), 0, size, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return fmt.Errorf("vecindex: mmap: %w", err)
	}
	m.data = data
	return nil
}

func scanWorkers() int {
	w := runtime.NumCPU() - 1
	if w > 4 {
		w = 4
	}
	if w < 1 {
		w = 1
	}
	return w
}

type cand struct {
	score float32
	rec   int32
}

func better(a, b cand) bool {
	return a.score > b.score || (a.score == b.score && a.rec < b.rec)
}

func sortTrim(c []cand, k int) []cand {
	sort.Slice(c, func(i, j int) bool { return better(c[i], c[j]) })
	if len(c) > k {
		c = c[:k]
	}
	return c
}

// scanRange scores records [lo, hi) and returns the top-k best-per-resource.
// The normalized query comes pre-quantized (q8, qScale: q[j] == q8[j]*qScale),
// so the dot product accumulates in int32 and is scaled back once per record:
// score = vecScale * qScale * sum(q8[j] * vec8[j]).
func (m *model) scanRange(q8 []int8, qScale float32, allowed []bool, lo, hi, k int) []cand {
	rs := m.recSize()
	nq := len(q8)
	// per-resource best via slices (indexed by resource), not a map
	n := len(m.resList)
	best := make([]cand, n)
	seen := make([]bool, n)
	for i := lo; i < hi; i++ {
		r := m.recs[i]
		if r.res < 0 || !allowed[r.res] {
			continue
		}
		off := i * rs
		scale := math.Float32frombits(binary.LittleEndian.Uint32(m.data[off : off+4]))
		vec := m.data[off+4 : off+rs]
		// unrolled int8 dot product: 8 independent accumulators
		var s0, s1, s2, s3, s4, s5, s6, s7 int32
		j := 0
		for ; j+8 <= nq; j += 8 {
			s0 += int32(q8[j]) * int32(int8(vec[j]))
			s1 += int32(q8[j+1]) * int32(int8(vec[j+1]))
			s2 += int32(q8[j+2]) * int32(int8(vec[j+2]))
			s3 += int32(q8[j+3]) * int32(int8(vec[j+3]))
			s4 += int32(q8[j+4]) * int32(int8(vec[j+4]))
			s5 += int32(q8[j+5]) * int32(int8(vec[j+5]))
			s6 += int32(q8[j+6]) * int32(int8(vec[j+6]))
			s7 += int32(q8[j+7]) * int32(int8(vec[j+7]))
		}
		for ; j < nq; j++ {
			s0 += int32(q8[j]) * int32(int8(vec[j]))
		}
		c := cand{score: scale * qScale * float32(s0+s1+s2+s3+s4+s5+s6+s7), rec: int32(i)}
		if !seen[r.res] || better(c, best[r.res]) {
			best[r.res] = c
			seen[r.res] = true
		}
	}
	out := make([]cand, 0, n)
	for res := range seen {
		if seen[res] {
			out = append(out, best[res])
		}
	}
	return sortTrim(out, k)
}

// Search returns the best hit per resource, top k by score, restricted to the
// given spaces. An unknown model yields no hits and no error.
func (ix *Index) Search(modelName string, query []float32, spaceRootIDs map[string]bool, k int) ([]Hit, error) {
	if k <= 0 {
		return nil, nil
	}
	ix.mu.RLock()
	m := ix.models[modelName]
	ix.mu.RUnlock()
	if m == nil {
		return nil, nil
	}
	if len(query) != m.dim {
		return nil, ErrDimMismatch
	}
	var norm float64
	for _, x := range query {
		norm += float64(x) * float64(x)
	}
	if norm == 0 {
		return nil, nil
	}
	inv := float32(1 / math.Sqrt(norm))
	q := make([]float32, len(query))
	var qMax float32
	for i, x := range query {
		q[i] = x * inv
		if a := float32(math.Abs(float64(q[i]))); a > qMax {
			qMax = a
		}
	}
	// quantize the query once: q8[j]*qScale == q[j]
	qScale := qMax / 127
	q8 := make([]int8, len(q))
	for j, x := range q {
		if qScale > 0 {
			q8[j] = int8(math.Round(float64(x / qScale)))
		}
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	n := len(m.recs)
	if n == 0 {
		return nil, nil
	}
	allowed := make([]bool, len(m.resList))
	for i, e := range m.resList {
		allowed[i] = e != nil && spaceRootIDs[e.space]
	}
	workers := scanWorkers()
	if maxW := (n + 511) / 512; workers > maxW {
		workers = maxW
	}
	chunk := (n + workers - 1) / workers
	parts := make([][]cand, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		lo, hi := w*chunk, (w+1)*chunk
		if hi > n {
			hi = n
		}
		wg.Add(1)
		go func(w, lo, hi int) {
			defer wg.Done()
			parts[w] = m.scanRange(q8, qScale, allowed, lo, hi, k)
		}(w, lo, hi)
	}
	wg.Wait()

	mergedBest := make([]cand, len(m.resList))
	mergedSeen := make([]bool, len(m.resList))
	for _, p := range parts {
		for _, c := range p {
			res := m.recs[c.rec].res
			if !mergedSeen[res] || better(c, mergedBest[res]) {
				mergedBest[res] = c
				mergedSeen[res] = true
			}
		}
	}
	all := make([]cand, 0, len(m.resList))
	for res := range mergedSeen {
		if mergedSeen[res] {
			all = append(all, mergedBest[res])
		}
	}
	all = sortTrim(all, k)
	hits := make([]Hit, 0, len(all))
	for _, c := range all {
		r := m.recs[c.rec]
		e := m.resList[r.res]
		hits = append(hits, Hit{
			ResourceID: e.id, SpaceRootID: e.space,
			Start: int(r.start), End: int(r.end), TMs: int(r.tms), Score: c.score,
		})
	}
	return hits, nil
}

// Delete removes the resource from all models.
func (ix *Index) Delete(resourceID string) error {
	_, err := ix.deleteWhere(func(e *resEntry) bool { return e.id == resourceID })
	return err
}

// DeleteSpace removes every resource of the space from all models and returns
// the number of distinct resources removed.
func (ix *Index) DeleteSpace(spaceRootID string) (int, error) {
	return ix.deleteWhere(func(e *resEntry) bool { return e.space == spaceRootID })
}

func (ix *Index) deleteWhere(match func(*resEntry) bool) (int, error) {
	ix.mu.RLock()
	models := make([]*model, 0, len(ix.models))
	for _, m := range ix.models {
		models = append(models, m)
	}
	ix.mu.RUnlock()
	distinct := map[string]bool{}
	for _, m := range models {
		if err := ix.deleteInModel(m, match, distinct); err != nil {
			return len(distinct), err
		}
	}
	return len(distinct), nil
}

func (ix *Index) deleteInModel(m *model, match func(*resEntry) bool, distinct map[string]bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var victims []int32
	for i, e := range m.resList {
		if e != nil && match(e) {
			victims = append(victims, int32(i))
		}
	}
	if len(victims) == 0 {
		return nil
	}
	err := ix.db.Update(func(tx *bolt.Tx) error {
		resB, recB := tx.Bucket(bucketRes(m.name)), tx.Bucket(bucketRec(m.name))
		for _, v := range victims {
			e := m.resList[v]
			for _, id := range e.recs {
				if err := recB.Delete(recKey(int(id))); err != nil {
					return err
				}
			}
			if err := resB.Delete([]byte(e.id)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("vecindex: delete: %w", err)
	}
	for _, v := range victims {
		e := m.resList[v]
		distinct[e.id] = true
		m.dead += len(e.recs)
		delete(m.resByID, e.id)
		m.resList[v] = nil
	}
	return ix.compactIfNeeded(m)
}

func (ix *Index) compactIfNeeded(m *model) error {
	total := len(m.recs)
	if total == 0 || m.dead*compactDen <= total*compactNum {
		return nil
	}
	return ix.compact(m)
}

// compact rewrites the model file with live records only; callers hold m.mu.
func (ix *Index) compact(m *model) error {
	rs := m.recSize()
	mapping := make([]int32, len(m.recs))
	newRecs := make([]recMeta, 0, len(m.recs)-m.dead)
	newPath := ix.modelPath(m.name, m.gen+1)
	tmp, err := os.OpenFile(newPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("vecindex: compact: %w", err)
	}
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(newPath)
		return fmt.Errorf("vecindex: compact: %w", err)
	}
	buf := make([]byte, 0, 1<<20)
	for i, r := range m.recs {
		mapping[i] = -1
		if r.res < 0 || m.resList[r.res] == nil {
			continue
		}
		mapping[i] = int32(len(newRecs))
		newRecs = append(newRecs, r)
		buf = append(buf, m.data[i*rs:(i+1)*rs]...)
		if len(buf) >= 1<<20-rs {
			if _, err := tmp.Write(buf); err != nil {
				return fail(err)
			}
			buf = buf[:0]
		}
	}
	if _, err := tmp.Write(buf); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := ix.syncDir(); err != nil {
		return fail(err)
	}
	newIDs := make(map[int32][]int32, len(m.resByID))
	err = ix.db.Update(func(tx *bolt.Tx) error {
		resB := tx.Bucket(bucketRes(m.name))
		if err := tx.Bucket(bucketMeta).Put([]byte(m.name), metaValue(m.dim, m.gen+1)); err != nil {
			return err
		}
		if err := tx.DeleteBucket(bucketRec(m.name)); err != nil {
			return err
		}
		recB, err := tx.CreateBucket(bucketRec(m.name))
		if err != nil {
			return err
		}
		for idx, e := range m.resList {
			if e == nil {
				continue
			}
			sr := storedRes{Space: e.space, Version: e.version}
			ids := make([]int32, 0, len(e.recs))
			for _, old := range e.recs {
				nid := mapping[old]
				r := newRecs[nid]
				ids = append(ids, nid)
				sr.Records = append(sr.Records, storedRec{ID: int(nid), Start: int(r.start), End: int(r.end), TMs: int(r.tms)})
				if err := recB.Put(recKey(int(nid)), []byte(e.id)); err != nil {
					return err
				}
			}
			raw, err := json.Marshal(sr)
			if err != nil {
				return err
			}
			if err := resB.Put([]byte(e.id), raw); err != nil {
				return err
			}
			newIDs[int32(idx)] = ids
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	// Committed: the new generation is authoritative. Whatever fails below
	// leaves only a stale file that Open removes.
	_ = m.unmap()
	_ = m.f.Close()
	oldPath := m.path
	m.f, m.path, m.gen = tmp, newPath, m.gen+1
	_ = os.Remove(oldPath)
	m.recs = newRecs
	m.dead = 0
	for idx, ids := range newIDs {
		m.resList[idx].recs = ids
	}
	return m.remap()
}
