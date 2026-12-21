package nomidostore

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"time"

	bolt "go.etcd.io/bbolt"
)

// JobKind is the kind of AI work a job stands for.
type JobKind string

const (
	JobOCR   JobKind = "ocr"
	JobImage JobKind = "image"
	JobVideo JobKind = "video"
	JobEmbed JobKind = "embed"
)

// Job is one persistent unit of AI work.
type Job struct {
	ResourceID  string    `json:"resource_id"`
	SpaceRootID string    `json:"space_root_id"`
	Version     string    `json:"version"`
	MimeType    string    `json:"mime_type"`
	Name        string    `json:"name"`
	Size        uint64    `json:"size"`
	Kind        JobKind   `json:"kind"`
	Attempts    int       `json:"attempts"`
	NextAttempt time.Time `json:"next_attempt"`
	Running     bool      `json:"running"`
}

// Queue is the persistent job queue.
type Queue struct {
	db *bolt.DB
}

func jobKey(resourceID string, kind JobKind) []byte {
	return []byte(resourceID + "|" + string(kind))
}

// dueKey orders pending jobs by NextAttempt: 8 bytes big-endian (sign flipped), '|', job key.
func dueKey(j Job) []byte {
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(j.NextAttempt.UnixNano())^(1<<63))
	return append(append(ts[:], '|'), jobKey(j.ResourceID, j.Kind)...)
}

func loadJob(b *bolt.Bucket, key []byte) (Job, bool) {
	raw := b.Get(key)
	if raw == nil {
		return Job{}, false
	}
	var j Job
	if err := json.Unmarshal(raw, &j); err != nil {
		return Job{}, false
	}
	return j, true
}

// removeJob deletes a job and its due entry.
func removeJob(tx *bolt.Tx, key []byte) error {
	jobs, due := tx.Bucket(bucketJobs), tx.Bucket(bucketDue)
	if old, ok := loadJob(jobs, key); ok && !old.Running {
		if err := due.Delete(dueKey(old)); err != nil {
			return err
		}
	}
	return jobs.Delete(key)
}

// saveJob stores j (replacing any previous state) and keeps the due index in step.
func saveJob(tx *bolt.Tx, j Job) error {
	jobs, due := tx.Bucket(bucketJobs), tx.Bucket(bucketDue)
	key := jobKey(j.ResourceID, j.Kind)
	if old, ok := loadJob(jobs, key); ok && !old.Running {
		if err := due.Delete(dueKey(old)); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := jobs.Put(key, raw); err != nil {
		return err
	}
	if !j.Running {
		return due.Put(dueKey(j), []byte{})
	}
	return nil
}

// rebuildDue recreates the due index from the jobs bucket.
func rebuildDue(tx *bolt.Tx) error {
	if err := tx.DeleteBucket(bucketDue); err != nil && err != bolt.ErrBucketNotFound {
		return err
	}
	due, err := tx.CreateBucket(bucketDue)
	if err != nil {
		return err
	}
	return tx.Bucket(bucketJobs).ForEach(func(_, v []byte) error {
		var j Job
		if json.Unmarshal(v, &j) != nil || j.Running {
			return nil
		}
		return due.Put(dueKey(j), []byte{})
	})
}

// Enqueue adds a job. An existing job with another Version is replaced and reset
// to pending; the same Version is a no-op.
func (q *Queue) Enqueue(j Job) error {
	return q.db.Update(func(tx *bolt.Tx) error {
		if old, ok := loadJob(tx.Bucket(bucketJobs), jobKey(j.ResourceID, j.Kind)); ok && old.Version == j.Version {
			return nil
		}
		j.Attempts = 0
		j.Running = false
		if j.NextAttempt.IsZero() {
			j.NextAttempt = time.Now()
		}
		return saveJob(tx, j)
	})
}

// Next returns the pending job with the oldest NextAttempt <= now and marks it running.
func (q *Queue) Next(now time.Time) (Job, bool, error) {
	var (
		best  Job
		found bool
	)
	err := q.db.Update(func(tx *bolt.Tx) error {
		jobs, due := tx.Bucket(bucketJobs), tx.Bucket(bucketDue)
		limit := make([]byte, 8)
		binary.BigEndian.PutUint64(limit, uint64(now.UnixNano())^(1<<63))
		for {
			k, _ := due.Cursor().First()
			if k == nil || bytes.Compare(k[:8], limit) > 0 {
				return nil
			}
			dk := append([]byte(nil), k...)
			j, ok := loadJob(jobs, dk[9:])
			if err := due.Delete(dk); err != nil {
				return err
			}
			if !ok || j.Running {
				continue
			}
			j.Running = true
			if err := saveJob(tx, j); err != nil {
				return err
			}
			best, found = j, true
			return nil
		}
	})
	if err != nil {
		return Job{}, false, err
	}
	return best, found, nil
}

// Done deletes the job only when the stored Version equals version.
func (q *Queue) Done(resourceID string, kind JobKind, version string) error {
	return q.db.Update(func(tx *bolt.Tx) error {
		key := jobKey(resourceID, kind)
		raw := tx.Bucket(bucketJobs).Get(key)
		if raw == nil {
			return nil
		}
		if j, ok := loadJob(tx.Bucket(bucketJobs), key); ok && j.Version != version {
			return nil
		}
		return removeJob(tx, key)
	})
}

func (q *Queue) retry(resourceID string, kind JobKind, version string, guard bool, after time.Duration) error {
	return q.db.Update(func(tx *bolt.Tx) error {
		j, ok := loadJob(tx.Bucket(bucketJobs), jobKey(resourceID, kind))
		if !ok || (guard && j.Version != version) {
			return nil
		}
		j.Attempts++
		j.Running = false
		j.NextAttempt = time.Now().Add(after)
		return saveJob(tx, j)
	})
}

// Retry increments Attempts, schedules the next attempt and marks the job pending.
func (q *Queue) Retry(resourceID string, kind JobKind, after time.Duration) error {
	return q.retry(resourceID, kind, "", false, after)
}

// RetryVersion is Retry, a no-op when the stored Version differs from version.
func (q *Queue) RetryVersion(resourceID string, kind JobKind, version string, after time.Duration) error {
	return q.retry(resourceID, kind, version, true, after)
}

// Drop deletes one job.
func (q *Queue) Drop(resourceID string, kind JobKind) error {
	return q.db.Update(func(tx *bolt.Tx) error {
		return removeJob(tx, jobKey(resourceID, kind))
	})
}

// DropVersion deletes one job only when its stored Version equals version.
func (q *Queue) DropVersion(resourceID string, kind JobKind, version string) error {
	return q.db.Update(func(tx *bolt.Tx) error {
		key := jobKey(resourceID, kind)
		if j, ok := loadJob(tx.Bucket(bucketJobs), key); ok && j.Version != version {
			return nil
		}
		return removeJob(tx, key)
	})
}

// DropResource deletes every job of a resource.
func (q *Queue) DropResource(resourceID string) error {
	return q.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketJobs)
		prefix := resourceID + "|"
		var keys [][]byte
		c := b.Cursor()
		for k, _ := c.Seek([]byte(prefix)); k != nil && strings.HasPrefix(string(k), prefix); k, _ = c.Next() {
			keys = append(keys, append([]byte(nil), k...))
		}
		for _, k := range keys {
			if err := removeJob(tx, k); err != nil {
				return err
			}
		}
		return nil
	})
}

// RecoverRunning resets every running job to pending and returns how many.
func (q *Queue) RecoverRunning() (int, error) {
	n := 0
	err := q.db.Update(func(tx *bolt.Tx) error {
		var running []Job
		err := tx.Bucket(bucketJobs).ForEach(func(_, v []byte) error {
			var j Job
			if json.Unmarshal(v, &j) == nil && j.Running {
				running = append(running, j)
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, j := range running {
			j.Running = false
			if err := saveJob(tx, j); err != nil {
				return err
			}
		}
		n = len(running)
		return nil
	})
	return n, err
}

// Len returns the number of queued jobs.
func (q *Queue) Len() (int, error) {
	n := 0
	err := q.db.View(func(tx *bolt.Tx) error {
		n = tx.Bucket(bucketJobs).Stats().KeyN
		return nil
	})
	return n, err
}

// Backoff returns retryAfter when positive, else min(5s*2^attempts, 1h).
func Backoff(attempts int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}
	if attempts < 0 {
		attempts = 0
	}
	if attempts >= 12 {
		return time.Hour
	}
	d := 5 * time.Second << uint(attempts)
	if d > time.Hour {
		return time.Hour
	}
	return d
}
