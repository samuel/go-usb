package usb

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
)

// sysfsObject reads attribute files relative to a base path within an fs.FS.
type sysfsObject struct {
	fs       fs.FS
	basePath string
}

func (so *sysfsObject) readAttr(name string) ([]byte, error) {
	path := filepath.Join(so.basePath, name)
	b, err := fs.ReadFile(so.fs, path)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to read %s: %w", path, err)
	}
	for len(b) != 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

func (so *sysfsObject) readString(name string) (string, error) {
	b, err := so.readAttr(name)
	return string(b), err
}

// readLink returns the base name the symlink attribute points to, for example
// the bound driver named by the "driver" symlink.
func (so *sysfsObject) readLink(name string) (string, error) {
	target, err := fs.ReadLink(so.fs, filepath.Join(so.basePath, name))
	if err != nil {
		return "", err
	}
	return filepath.Base(target), nil
}

func (so *sysfsObject) readInt64(name string, base int) (int64, error) {
	b, err := so.readAttr(name)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseInt(string(b), base, 64)
	if err != nil {
		return 0, fmt.Errorf("usb: invalid integer %q for %s: %w", string(b), filepath.Join(so.basePath, name), err)
	}
	return v, nil
}
