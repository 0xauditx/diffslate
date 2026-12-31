// Package tx serializes repository mutations and journals their inverses.
package tx

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/0xauditx/diffslate/internal/gitx"
	"github.com/0xauditx/diffslate/internal/model"
)

var ErrLocked = errors.New("diffslate transaction lock held")
var ErrRecovery = errors.New("interrupted transaction, run Recover before writing")

// The directory flock guards creation and removal of the named lock, even
// when a process dies between O_EXCL and recording its PID.
func locked(repo *gitx.Repo, recovering bool, fn func(string, []model.TxRecord) error) (err error) {
	root := repo.PrivateDir()
	if err = gitx.PrivateDirectory(root); err != nil {
		return err
	}
	d, err := os.Open(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrLocked
		}
		return err
	}
	path := filepath.Join(root, "lock")
	if recovering {
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	stale := errors.Is(err, os.ErrExist)
	if err != nil && !stale {
		return err
	}
	if !stale {
		defer func() { err = errors.Join(err, os.Remove(path), gitx.SyncDir(root)) }()
		_, err = fmt.Fprintf(lock, "%d %s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
		if err = errors.Join(err, lock.Sync(), lock.Close()); err != nil {
			return err
		}
	}
	dir := filepath.Join(root, "tx")
	if err = gitx.PrivateDirectory(dir); err != nil {
		return err
	}
	records, err := readJournal(dir)
	if err != nil {
		return err
	}
	for i := range records {
		t := &records[i]
		switch t.State {
		case model.Committed, model.Recovered:
			continue
		case model.Preparing, model.Prepared, model.Applying, model.RecoveryRequired:
			if t.State != model.RecoveryRequired {
				if err = save(dir, t, model.RecoveryRequired); err != nil {
					return err
				}
			}
			if !recovering {
				return fmt.Errorf("%s: %w", t.ID, ErrRecovery)
			}
		default:
			return fmt.Errorf("%s: unknown journal state", t.ID)
		}
	}
	if stale {
		return errors.Join(ErrLocked, ErrRecovery)
	}
	return fn(dir, records)
}

type envelope struct {
	Record json.RawMessage
	SHA256 string
}

func save(dir string, t *model.TxRecord, state model.TxState) error {
	next := *t
	next.State = state
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	data, err := json.Marshal(envelope{b, model.Hash(b)})
	if err != nil {
		return err
	}
	if state == model.Prepared {
		// This durable marker distinguishes a missing backup from a crash
		// during the first publish, before any mutation could have begun.
		if err = gitx.WriteAtomic(filepath.Join(dir, t.ID, "prepared"), []byte(t.ID), 0600, true); err != nil {
			return err
		}
	}
	if err = gitx.WriteAtomic(filepath.Join(dir, t.ID, "record.json"), data, 0600, false); err != nil {
		return err
	}
	t.State = state
	return nil
}

func readJournal(dir string) ([]model.TxRecord, error) {
	dirs, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var records []model.TxRecord
	for _, entry := range dirs {
		id := entry.Name()
		if _, err = strconv.ParseUint(id, 10, 64); err != nil || len(id) != 20 || !entry.IsDir() {
			return nil, fmt.Errorf("invalid transaction directory %q", id)
		}
		path := filepath.Join(dir, id, "record.json")
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if _, e := os.Lstat(filepath.Join(dir, id, "prepared")); !errors.Is(e, os.ErrNotExist) {
				return nil, fmt.Errorf("%s: missing transaction backup: %w", id, ErrRecovery)
			}
			// Crash before the very first atomic publish. No apply was possible.
			records = append(records, model.TxRecord{ID: id, State: model.Preparing})
			continue
		}
		if err != nil {
			return nil, err
		}
		var e envelope
		if err = json.Unmarshal(b, &e); err != nil {
			return nil, err
		}
		if model.Hash(e.Record) != e.SHA256 {
			return nil, fmt.Errorf("%s: journal checksum mismatch", id)
		}
		var t model.TxRecord
		if err = json.Unmarshal(e.Record, &t); err != nil {
			return nil, err
		}
		if id != t.ID {
			return nil, fmt.Errorf("%s: journal ID mismatch", id)
		}
		records = append(records, t)
	}
	return records, nil
}

func nextID(records []model.TxRecord) string {
	var last uint64
	if len(records) > 0 {
		last, _ = strconv.ParseUint(records[len(records)-1].ID, 10, 64)
	}
	return fmt.Sprintf("%020d", last+1)
}
