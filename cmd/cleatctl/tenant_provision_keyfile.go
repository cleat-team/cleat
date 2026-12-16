package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const tenantKeyFileLimit = 8 << 10

type tenantKeyFile struct {
	TenantID string `json:"tenant_id"`
	KeyID    string `json:"key_id"`
	Secret   string `json:"secret"`
}

// encodeTenantKeyFile defines the exact fields persisted to the private
// reservation. Use the same encoding to check the on-disk size before saving.
func encodeTenantKeyFile(key tenantKeyFile) ([]byte, error) {
	data, err := json.Marshal(map[string]string{
		"tenant_id": key.TenantID,
		"key_id":    key.KeyID,
		"secret":    key.Secret,
	})
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func readTenantKeyFile(path string) (tenantKeyFile, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ELOOP) {
		return tenantKeyFile{}, errors.New("key file must not be a symbolic link")
	}
	if err != nil {
		return tenantKeyFile{}, errors.New("could not open key file")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return tenantKeyFile{}, errors.New("key file must be a readable regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, tenantKeyFileLimit+1))
	var key tenantKeyFile
	if err != nil || len(data) > tenantKeyFileLimit || json.Unmarshal(data, &key) != nil {
		return tenantKeyFile{}, errors.New("key file is incomplete or invalid")
	}
	key.TenantID = canonicalTenantUUID(key.TenantID)
	key.KeyID = canonicalTenantUUID(key.KeyID)
	if key.TenantID == "" || key.KeyID == "" || strings.TrimSpace(key.Secret) == "" {
		return tenantKeyFile{}, errors.New("key file is incomplete or invalid")
	}
	return key, nil
}

type tenantKeyReservation struct {
	path string
	file *os.File
	info os.FileInfo
}

func reserveTenantKeyFile(path string) (*tenantKeyReservation, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, os.ErrExist
		}
		return nil, errors.New("could not reserve key file")
	}
	r := &tenantKeyReservation{path: path, file: f}
	r.info, err = f.Stat()
	if err != nil {
		return r, errors.New("could not stat reserved key file")
	}
	if err := f.Chmod(0600); err != nil {
		return r, errors.New("could not set key file mode")
	}
	return r, nil
}

func (r *tenantKeyReservation) close() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// The output directory is operator-controlled. The identity check and
// unlink are separate operations, so directory entries must not be raced.
func (r *tenantKeyReservation) cleanup(requireEmpty bool, stderr io.Writer) {
	defer r.close()
	pathInfo, err := os.Lstat(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	info := r.info
	if requireEmpty {
		info, _ = r.file.Stat()
	}
	if err != nil || info == nil || !os.SameFile(info, pathInfo) ||
		(requireEmpty && (info.Size() != 0 || pathInfo.Size() != 0)) {
		fmt.Fprintf(stderr, "warning: left key output path %q in place; could not verify the reservation\n", r.path)
		return
	}
	if err := os.Remove(r.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "warning: could not remove reserved key file %q\n", r.path)
	}
}

type tenantKeySaveOps struct {
	write func(io.Writer, tenantKeyFile) error
	sync  func(*os.File) error
	close func(*tenantKeyReservation) error
}

func tenantKeyOSOps() tenantKeySaveOps {
	return tenantKeySaveOps{
		write: func(w io.Writer, key tenantKeyFile) error {
			data, err := encodeTenantKeyFile(key)
			if err != nil {
				return err
			}
			_, err = w.Write(data)
			return err
		},
		sync:  (*os.File).Sync,
		close: (*tenantKeyReservation).close,
	}
}

func (r *tenantKeyReservation) save(key tenantKeyFile, ops tenantKeySaveOps) error {
	if err := ops.write(r.file, key); err != nil {
		return errors.New("could not write key file")
	}
	if err := ops.sync(r.file); err != nil {
		return errors.New("could not sync key file")
	}
	dir, err := os.Open(filepath.Dir(r.path))
	if err != nil {
		return errors.New("could not open key file directory")
	}
	syncErr := ops.sync(dir)
	closeErr := dir.Close()
	if syncErr != nil {
		return errors.New("could not sync key file directory")
	}
	if closeErr != nil {
		return errors.New("could not close key file directory")
	}
	if err := ops.close(r); err != nil {
		return errors.New("could not close key file")
	}
	info, err := os.Lstat(r.path)
	if err != nil || !os.SameFile(r.info, info) {
		return errors.New("key output path no longer refers to the saved file")
	}
	return nil
}
