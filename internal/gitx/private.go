package gitx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func SyncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// PrivateDirectory creates one level under an already trusted parent.
func PrivateDirectory(path string) error {
	err := os.Mkdir(path, 0700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 {
		return fmt.Errorf("unsafe private directory %q", filepath.Base(path))
	}
	return SyncDir(filepath.Dir(path))
}

// WriteAtomic syncs the new inode before publishing its name. Immutable
// records are linked without replacing an existing name.
func WriteAtomic(path string, data []byte, mode os.FileMode, immutable bool) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".diffslate-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() {
		if name != "" {
			err = errors.Join(err, os.Remove(name))
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if immutable {
		if err = os.Link(name, path); err != nil {
			return err
		}
		if err = os.Remove(name); err != nil {
			return err
		}
	} else if err = os.Rename(name, path); err != nil {
		return err
	}
	name = ""
	return SyncDir(dir)
}
