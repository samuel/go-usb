package usb

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

// sysfsObject reads attribute files relative to a base path within an fs.FS.
type sysfsObject struct {
	fs       fs.FS
	basePath string
}

// readAttr returns an attribute's raw bytes. Binary attributes such as
// "descriptors" must be read with this so no data bytes are trimmed.
func (so *sysfsObject) readAttr(name string) ([]byte, error) {
	path := filepath.Join(so.basePath, name)
	b, err := fs.ReadFile(so.fs, path)
	if err != nil {
		return nil, fmt.Errorf("usb: failed to read %s: %w", path, err)
	}
	return b, nil
}

// readString returns a text attribute without the newline the kernel appends.
func (so *sysfsObject) readString(name string) (string, error) {
	b, err := so.readAttr(name)
	return strings.TrimSuffix(string(b), "\n"), err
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

// readInt64 parses an integer attribute. Surrounding whitespace is ignored
// because the kernel pads some attributes (for example "%2d").
func (so *sysfsObject) readInt64(name string, base int) (int64, error) {
	b, err := so.readAttr(name)
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(b))
	v, err := strconv.ParseInt(s, base, 64)
	if err != nil {
		return 0, fmt.Errorf("usb: invalid integer %q for %s: %w", s, filepath.Join(so.basePath, name), err)
	}
	return v, nil
}
