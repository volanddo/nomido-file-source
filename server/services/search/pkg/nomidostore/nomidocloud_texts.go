package nomidostore

import (
	"encoding/json"

	bolt "go.etcd.io/bbolt"
)

// TextEntry is one cached extracted text. Source is "local" or "ocr".
type TextEntry struct {
	Version     string `json:"version"`
	Text        string `json:"text"`
	Source      string `json:"source"`
	SpaceRootID string `json:"space_root_id"`
}

// Texts is the extracted text cache.
type Texts struct {
	db *bolt.DB
}

// Put stores the entry of a resource.
func (t *Texts) Put(resourceID string, e TextEntry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	return t.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketTexts).Put([]byte(resourceID), raw)
	})
}

// Get returns the entry of a resource.
func (t *Texts) Get(resourceID string) (TextEntry, bool, error) {
	var (
		e  TextEntry
		ok bool
	)
	err := t.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketTexts).Get([]byte(resourceID))
		if raw == nil {
			return nil
		}
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return e, ok, err
}

// Delete removes the entry of a resource.
func (t *Texts) Delete(resourceID string) error {
	return t.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketTexts).Delete([]byte(resourceID))
	})
}

// ForEach visits every entry in a read transaction and stops on the first error.
func (t *Texts) ForEach(fn func(resourceID string, e TextEntry) error) error {
	return t.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketTexts).ForEach(func(k, v []byte) error {
			var e TextEntry
			if err := json.Unmarshal(v, &e); err != nil {
				return err
			}
			return fn(string(k), e)
		})
	})
}

// DeleteSpace removes every entry of a space and returns how many.
func (t *Texts) DeleteSpace(spaceRootID string) (int, error) {
	n := 0
	err := t.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTexts)
		var keys [][]byte
		err := b.ForEach(func(k, v []byte) error {
			var e TextEntry
			if err := json.Unmarshal(v, &e); err != nil {
				return nil
			}
			if e.SpaceRootID == spaceRootID {
				keys = append(keys, append([]byte(nil), k...))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := b.Delete(k); err != nil {
				return err
			}
		}
		n = len(keys)
		return nil
	})
	return n, err
}
