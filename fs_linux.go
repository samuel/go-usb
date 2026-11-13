package usb

import (
	"errors"
	"io/fs"
)

func fileExists(fsys fs.FS, path string) (bool, error) {
	if st, ok := fsys.(fs.StatFS); ok {
		_, err := st.Stat(path)
		if err == nil {
			return true, nil
		}
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	f, err := fsys.Open(path)
	if err == nil {
		_ = f.Close()
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}
