// Package safefile syncs a backup before publishing a replacement.
package safefile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
)

// Replace refuses unexpected changes. Callers serialize the entire read/modify/write
// transaction and validate the original document before calling this function.
func Replace(path string, expected, next []byte, backupSuffix string) error {
	current, err := os.ReadFile(path)
	switch {
	case err == nil:
		if expected == nil || !bytes.Equal(current, expected) {
			return errors.New("file changed; refusing overwrite")
		}
		if err := publish(path+backupSuffix, current); err != nil {
			return err
		}
	case os.IsNotExist(err):
		if expected != nil {
			return errors.New("file disappeared; refusing to recreate it")
		}
	default:
		return err
	}
	return publish(path, next)
}

func publish(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".wbmux-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(name, path)
}
