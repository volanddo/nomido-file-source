// Package nomidostore holds the persistent AI job queue and the extracted text
// cache of the search service, backed by one bbolt file.
package nomidostore

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bucketJobs  = []byte("jobs")
	bucketTexts = []byte("texts")
	bucketState = []byte("state")
	bucketDue   = []byte("jobsdue")
)

// Store is the bbolt-backed store.
type Store struct {
	db *bolt.DB
}

// Dir returns the Nomidocloud data directory below the search data path.
func Dir(datapath string) string { return filepath.Join(datapath, "nomidocloud") }

// TempDir returns the directory for temporary copies of resources.
func TempDir(datapath string) string { return filepath.Join(Dir(datapath), "tmp") }

// Open creates dir (0700) and opens nomidocloud.db (0600) inside it.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("nomidostore: create dir: %w", err)
	}
	db, err := bolt.Open(filepath.Join(dir, "nomidocloud.db"), 0o600, &bolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("nomidostore: open db: %w", err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bucketJobs, bucketTexts, bucketState} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return rebuildDue(tx)
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("nomidostore: create buckets: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the underlying database for sibling packages (vector index).
func (s *Store) DB() *bolt.DB { return s.db }

// Queue returns the job queue view.
func (s *Store) Queue() *Queue { return &Queue{db: s.db} }

// Texts returns the text cache view.
func (s *Store) Texts() *Texts { return &Texts{db: s.db} }

// GetState reads a state value.
func (s *Store) GetState(key string) (string, bool, error) {
	var (
		val string
		ok  bool
	)
	err := s.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket(bucketState).Get([]byte(key))
		if v != nil {
			val, ok = string(v), true
		}
		return nil
	})
	return val, ok, err
}

// PutState writes a state value.
func (s *Store) PutState(key, value string) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketState).Put([]byte(key), []byte(value))
	})
}
