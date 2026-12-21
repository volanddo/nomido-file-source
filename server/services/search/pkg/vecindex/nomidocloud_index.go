// Package vecindex is the on-disk, int8-quantized vector index of the search
// service. One append-only file per embedding model holds the vectors; a
// shared bbolt database maps records to resources, spaces and passages.
package vecindex

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	bolt "go.etcd.io/bbolt"
)

// ErrDimMismatch reports a vector whose length differs from the model's dim.
var ErrDimMismatch = errors.New("vecindex: dimension mismatch")

var (
	bucketMeta = []byte("vecmeta")
	modelRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// compactNumerator/compactDenominator: compact when tombstones exceed 30 %.
const (
	compactNum = 3
	compactDen = 10
)

// Entry is one vector of a resource. Start/End are byte offsets into the
// cached text (-1 for CLIP); TMs is the video frame time (-1 otherwise).
type Entry struct {
	Vector []float32
	Start  int
	End    int
	TMs    int
}

// Hit is one search result: the best passage of a resource.
type Hit struct {
	ResourceID  string
	SpaceRootID string
	Start       int
	End         int
	TMs         int
	Score       float32
}

type storedRec struct {
	ID    int `json:"id"`
	Start int `json:"start"`
	End   int `json:"end"`
	TMs   int `json:"tms"`
}

type storedRes struct {
	Space   string      `json:"space"`
	Version string      `json:"version"`
	Records []storedRec `json:"records"`
}

type resEntry struct {
	id, space, version string
	recs               []int32
}

type recMeta struct {
	res             int32 // index into model.resList, -1 when never owned
	start, end, tms int32
}

type model struct {
	name    string
	dim     int
	gen     uint64
	path    string
	mu      sync.RWMutex
	f       *os.File
	data    []byte
	recs    []recMeta
	resList []*resEntry // nil once the resource was deleted or replaced
	resByID map[string]int32
	dead    int
}

func (m *model) recSize() int { return 4 + m.dim }

// Index is the vector index.
type Index struct {
	dir    string
	db     *bolt.DB
	mu     sync.RWMutex
	models map[string]*model
}

func bucketRes(name string) []byte { return []byte("vecres/" + name) }
func bucketRec(name string) []byte { return []byte("vecrec/" + name) }

func recKey(id int) []byte {
	k := make([]byte, 8)
	binary.BigEndian.PutUint64(k, uint64(id))
	return k
}

// Open opens the index in dir (0700), sharing the caller-owned bbolt db.
func Open(dir string, db *bolt.DB) (*Index, error) {
	if db == nil {
		return nil, errors.New("vecindex: nil db")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("vecindex: create dir: %w", err)
	}
	ix := &Index{dir: dir, db: db, models: map[string]*model{}}
	metas := map[string]modelMeta{}
	err := db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketMeta)
		if err != nil {
			return err
		}
		return b.ForEach(func(k, v []byte) error {
			if len(v) >= 4 {
				metas[string(k)] = parseMeta(v)
			}
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("vecindex: read meta: %w", err)
	}
	for name, mt := range metas {
		m, err := ix.loadModel(name, mt.dim, mt.gen)
		if err != nil {
			_ = ix.Close()
			return nil, err
		}
		ix.models[name] = m
	}
	return ix, nil
}

func (ix *Index) modelPath(name string, gen uint64) string {
	return filepath.Join(ix.dir, fmt.Sprintf("%s.%d.vec", name, gen))
}

type modelMeta struct {
	dim int
	gen uint64
}

// metaValue encodes dim (4 bytes) and file generation (8 bytes), big endian.
func metaValue(dim int, gen uint64) []byte {
	v := make([]byte, 12)
	binary.BigEndian.PutUint32(v[:4], uint32(dim))
	binary.BigEndian.PutUint64(v[4:], gen)
	return v
}

func parseMeta(v []byte) modelMeta {
	mt := modelMeta{dim: int(binary.BigEndian.Uint32(v[:4]))}
	if len(v) >= 12 {
		mt.gen = binary.BigEndian.Uint64(v[4:12])
	}
	return mt
}

// removeStale deletes every <name>.<digits>.vec file except the keep path
// (leftovers of an interrupted compaction or of a superseded generation).
func (ix *Index) removeStale(name, keep string) {
	entries, err := os.ReadDir(ix.dir)
	if err != nil {
		return
	}
	prefix := name + "."
	for _, de := range entries {
		fn := de.Name()
		if !strings.HasPrefix(fn, prefix) || !strings.HasSuffix(fn, ".vec") {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(fn, prefix), ".vec")
		if mid == "" || strings.Trim(mid, "0123456789") != "" {
			continue
		}
		if p := filepath.Join(ix.dir, fn); p != keep {
			_ = os.Remove(p)
		}
	}
}

// syncDir fsyncs the index directory so a new file name is durable.
func (ix *Index) syncDir() error {
	d, err := os.Open(ix.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (ix *Index) loadModel(name string, dim int, gen uint64) (*model, error) {
	if !modelRe.MatchString(name) || dim <= 0 {
		return nil, fmt.Errorf("vecindex: invalid stored model %q", name)
	}
	m := &model{name: name, dim: dim, gen: gen, path: ix.modelPath(name, gen), resByID: map[string]int32{}}
	ix.removeStale(name, m.path)
	f, err := os.OpenFile(m.path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("vecindex: open %s: %w", m.path, err)
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	n := int(st.Size()) / m.recSize()
	if int(st.Size()) != n*m.recSize() { // drop a torn trailing append
		if err := f.Truncate(int64(n * m.recSize())); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	m.f = f
	m.recs = make([]recMeta, n)
	for i := range m.recs {
		m.recs[i].res = -1
	}
	err = ix.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRes(name))
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var sr storedRes
			if err := json.Unmarshal(v, &sr); err != nil {
				return nil // unreadable entry: its records stay dead
			}
			e := &resEntry{id: string(k), space: sr.Space, version: sr.Version}
			idx := int32(len(m.resList))
			for _, r := range sr.Records {
				if r.ID < 0 || r.ID >= n {
					continue
				}
				m.recs[r.ID] = recMeta{res: idx, start: int32(r.Start), end: int32(r.End), tms: int32(r.TMs)}
				e.recs = append(e.recs, int32(r.ID))
			}
			m.resList = append(m.resList, e)
			m.resByID[e.id] = idx
			return nil
		})
	})
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("vecindex: load %s: %w", name, err)
	}
	for _, r := range m.recs {
		if r.res < 0 {
			m.dead++
		}
	}
	if err := m.remap(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return m, nil
}

func (ix *Index) getOrCreate(name string, dim int) (*model, error) {
	if !modelRe.MatchString(name) {
		return nil, fmt.Errorf("vecindex: invalid model name %q", name)
	}
	if dim <= 0 {
		return nil, ErrDimMismatch
	}
	ix.mu.RLock()
	m := ix.models[name]
	ix.mu.RUnlock()
	if m != nil {
		if m.dim != dim {
			return nil, ErrDimMismatch
		}
		return m, nil
	}
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if m = ix.models[name]; m != nil {
		if m.dim != dim {
			return nil, ErrDimMismatch
		}
		return m, nil
	}
	err := ix.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketMeta)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(name), metaValue(dim, 0)); err != nil {
			return err
		}
		if _, err := tx.CreateBucketIfNotExists(bucketRes(name)); err != nil {
			return err
		}
		_, err = tx.CreateBucketIfNotExists(bucketRec(name))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("vecindex: create model: %w", err)
	}
	m, err = ix.loadModel(name, dim, 0)
	if err != nil {
		return nil, err
	}
	ix.models[name] = m
	return m, nil
}

// Close unmaps and closes the vector files; the shared db stays open.
func (ix *Index) Close() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	var first error
	for name, m := range ix.models {
		m.mu.Lock()
		if err := m.release(); err != nil && first == nil {
			first = err
		}
		m.mu.Unlock()
		delete(ix.models, name)
	}
	return first
}

func (m *model) release() error {
	err := m.unmap()
	if m.f != nil {
		if cerr := m.f.Close(); err == nil {
			err = cerr
		}
		m.f = nil
	}
	return err
}

// Put replaces the vectors of resourceID for the given model.
func (ix *Index) Put(modelName string, dim int, resourceID, spaceRootID, version string, entries []Entry) error {
	if resourceID == "" {
		return errors.New("vecindex: empty resource id")
	}
	for _, e := range entries {
		if len(e.Vector) != dim {
			return ErrDimMismatch
		}
	}
	m, err := ix.getOrCreate(modelName, dim)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	base := len(m.recs)
	rs := m.recSize()
	buf := make([]byte, len(entries)*rs)
	for i, e := range entries {
		quantize(e.Vector, buf[i*rs:(i+1)*rs])
	}
	if len(buf) > 0 {
		if _, err := m.f.WriteAt(buf, int64(base*rs)); err != nil {
			_ = m.f.Truncate(int64(base * rs))
			return fmt.Errorf("vecindex: append: %w", err)
		}
	}
	old, hadOld := m.resByID[resourceID]
	ne := &resEntry{id: resourceID, space: spaceRootID, version: version}
	sr := storedRes{Space: spaceRootID, Version: version}
	for i, e := range entries {
		id := base + i
		ne.recs = append(ne.recs, int32(id))
		sr.Records = append(sr.Records, storedRec{ID: id, Start: e.Start, End: e.End, TMs: e.TMs})
	}
	err = ix.db.Update(func(tx *bolt.Tx) error {
		resB, recB := tx.Bucket(bucketRes(modelName)), tx.Bucket(bucketRec(modelName))
		if hadOld {
			for _, id := range m.resList[old].recs {
				if err := recB.Delete(recKey(int(id))); err != nil {
					return err
				}
			}
		}
		if len(entries) == 0 {
			return resB.Delete([]byte(resourceID))
		}
		raw, err := json.Marshal(sr)
		if err != nil {
			return err
		}
		if err := resB.Put([]byte(resourceID), raw); err != nil {
			return err
		}
		for _, id := range ne.recs {
			if err := recB.Put(recKey(int(id)), []byte(resourceID)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = m.f.Truncate(int64(base * rs))
		return fmt.Errorf("vecindex: put: %w", err)
	}
	if hadOld {
		m.dead += len(m.resList[old].recs)
		m.resList[old] = nil
		delete(m.resByID, resourceID)
	}
	if len(entries) > 0 {
		idx := int32(len(m.resList))
		m.resList = append(m.resList, ne)
		m.resByID[resourceID] = idx
		for _, e := range entries {
			m.recs = append(m.recs, recMeta{res: idx, start: int32(e.Start), end: int32(e.End), tms: int32(e.TMs)})
		}
	}
	if err := m.remap(); err != nil {
		return err
	}
	return ix.compactIfNeeded(m)
}

// BatchRec is one resource with its vectors, for PutMany.
type BatchRec struct {
	ResourceID  string
	SpaceRootID string
	Version     string
	Entries     []Entry
}

// PutMany appends many resources in one file write, one bolt transaction and
// one remap. It is the bulk path for (re)indexing and benchmarks; Put stays
// the single-resource path.
func (ix *Index) PutMany(modelName string, dim int, recs []BatchRec) error {
	if len(recs) == 0 {
		return nil
	}
	total := 0
	for _, r := range recs {
		if r.ResourceID == "" {
			return errors.New("vecindex: empty resource id")
		}
		for _, e := range r.Entries {
			if len(e.Vector) != dim {
				return ErrDimMismatch
			}
		}
		total += len(r.Entries)
	}
	m, err := ix.getOrCreate(modelName, dim)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.recSize()
	base := len(m.recs)
	buf := make([]byte, total*rs)
	type pendingRes struct {
		r     BatchRec
		first int // first record id of this resource
	}
	pend := make([]pendingRes, 0, len(recs))
	next, w := base, 0
	for _, r := range recs {
		first := next
		for _, e := range r.Entries {
			quantize(e.Vector, buf[w*rs:(w+1)*rs])
			w++
			next++
		}
		pend = append(pend, pendingRes{r: r, first: first})
	}
	if len(buf) > 0 {
		if _, err := m.f.WriteAt(buf, int64(base*rs)); err != nil {
			_ = m.f.Truncate(int64(base * rs))
			return fmt.Errorf("vecindex: append: %w", err)
		}
	}
	err = ix.db.Update(func(tx *bolt.Tx) error {
		resB, recB := tx.Bucket(bucketRes(modelName)), tx.Bucket(bucketRec(modelName))
		for _, p := range pend {
			r := p.r
			if old, hadOld := m.resByID[r.ResourceID]; hadOld {
				for _, id := range m.resList[old].recs {
					if err := recB.Delete(recKey(int(id))); err != nil {
						return err
					}
				}
			}
			if len(r.Entries) == 0 {
				if err := resB.Delete([]byte(r.ResourceID)); err != nil {
					return err
				}
				continue
			}
			sr := storedRes{Space: r.SpaceRootID, Version: r.Version}
			for i, e := range r.Entries {
				id := p.first + i
				sr.Records = append(sr.Records, storedRec{ID: id, Start: e.Start, End: e.End, TMs: e.TMs})
				if err := recB.Put(recKey(id), []byte(r.ResourceID)); err != nil {
					return err
				}
			}
			raw, err := json.Marshal(sr)
			if err != nil {
				return err
			}
			if err := resB.Put([]byte(r.ResourceID), raw); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		_ = m.f.Truncate(int64(base * rs))
		return fmt.Errorf("vecindex: put many: %w", err)
	}
	for _, p := range pend {
		r := p.r
		if old, hadOld := m.resByID[r.ResourceID]; hadOld {
			m.dead += len(m.resList[old].recs)
			m.resList[old] = nil
			delete(m.resByID, r.ResourceID)
		}
		if len(r.Entries) == 0 {
			continue
		}
		idx := int32(len(m.resList))
		ne := &resEntry{id: r.ResourceID, space: r.SpaceRootID, version: r.Version}
		m.resList = append(m.resList, ne)
		m.resByID[r.ResourceID] = idx
		for i, e := range r.Entries {
			id := p.first + i
			ne.recs = append(ne.recs, int32(id))
			m.recs = append(m.recs, recMeta{res: idx, start: int32(e.Start), end: int32(e.End), tms: int32(e.TMs)})
		}
	}
	if err := m.remap(); err != nil {
		return err
	}
	return ix.compactIfNeeded(m)
}

// Version returns the stored version of a resource for a model.
func (ix *Index) Version(modelName, resourceID string) (string, bool, error) {
	ix.mu.RLock()
	m := ix.models[modelName]
	ix.mu.RUnlock()
	if m == nil {
		return "", false, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	idx, ok := m.resByID[resourceID]
	if !ok {
		return "", false, nil
	}
	return m.resList[idx].version, true, nil
}

// Models lists the models that have a vector file.
func (ix *Index) Models() ([]string, error) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]string, 0, len(ix.models))
	for n := range ix.models {
		out = append(out, n)
	}
	return out, nil
}

// ResourceIDs lists the resources with vectors for a model.
func (ix *Index) ResourceIDs(modelName string) ([]string, error) {
	ix.mu.RLock()
	m := ix.models[modelName]
	ix.mu.RUnlock()
	if m == nil {
		return nil, nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.resByID))
	for id := range m.resByID {
		out = append(out, id)
	}
	return out, nil
}

// DropModel removes the model's file and buckets.
func (ix *Index) DropModel(modelName string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	m := ix.models[modelName]
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err := ix.db.Update(func(tx *bolt.Tx) error {
		if b := tx.Bucket(bucketMeta); b != nil {
			if err := b.Delete([]byte(modelName)); err != nil {
				return err
			}
		}
		for _, bn := range [][]byte{bucketRes(modelName), bucketRec(modelName)} {
			if tx.Bucket(bn) != nil {
				if err := tx.DeleteBucket(bn); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("vecindex: drop model: %w", err)
	}
	_ = m.release()
	delete(ix.models, modelName)
	if err := os.Remove(m.path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("vecindex: remove file: %w", err)
	}
	return nil
}
