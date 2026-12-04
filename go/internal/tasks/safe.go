package tasks

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// Every file under tasks/ is the agent's (docs/design.md §4.12): kb follows no symbolic link along a path, opens
// only regular files, without blocking, and refuses a card.md or attachment with more than one hard link, as either
// could lead to a file the agent couldn't read itself. Each open is relative to the folder already opened, with
// O_NOFOLLOW, and the checks are made on what was opened, so a swap between a check and an open can't redirect it.

// Refused is a file kb won't read, write or serve, with why.
type Refused struct {
	Reason string
	Folder bool // it's a folder, which is never a card's file or an attachment
}

func (e *Refused) Error() string { return "refused: " + e.Reason }

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// root opens the workspace's tasks folder itself.
func (s Store) root() (*os.File, error) {
	fd, err := unix.Open(s.Dir, dirFlags, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || (errors.Is(err, unix.ENOTDIR) && isLink(unix.AT_FDCWD, s.Dir)) {
			return nil, &Refused{Reason: "the tasks folder is a symbolic link"}
		}
		return nil, &fs.PathError{Op: "open", Path: s.Dir, Err: err}
	}
	return os.NewFile(uintptr(fd), s.Dir), nil
}

// openDir opens a card's folder in the tasks folder, refusing a symbolic link; ErrNoCard where there's no folder.
func openDir(root *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(root.Fd()), name, dirFlags, 0)
	if errors.Is(err, unix.ENOTDIR) && isLink(int(root.Fd()), name) { // O_DIRECTORY wins over O_NOFOLLOW's ELOOP
		err = unix.ELOOP
	}
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, &Refused{Reason: "its folder is a symbolic link"}
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENOTDIR):
		return nil, ErrNoCard
	case err != nil:
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// isLink says whether a name in a folder is a symbolic link, without following it.
func isLink(dirfd int, name string) bool {
	var stat unix.Stat_t
	return unix.Fstatat(dirfd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) == nil && stat.Mode&unix.S_IFMT == unix.S_IFLNK
}

// openFile opens a file in a card's folder: no symbolic link, without blocking, and only a regular file with one
// link, checked on the file opened.
func openFile(folder *os.File, name string, flags int, mode uint32) (*os.File, error) {
	fd, err := unix.Openat(int(folder.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, mode)
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, &Refused{Reason: name + " is a symbolic link"}
	case errors.Is(err, unix.ENOENT):
		return nil, fs.ErrNotExist
	case errors.Is(err, unix.EISDIR):
		return nil, &Refused{Reason: name + " is not a regular file", Folder: true}
	case errors.Is(err, unix.ENXIO), errors.Is(err, unix.EOPNOTSUPP): // a socket
		return nil, &Refused{Reason: name + " is not a regular file"}
	case err != nil:
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if refused := regular(&stat); refused != nil {
		unix.Close(fd)
		refused.Reason = name + " " + refused.Reason
		refused.Folder = stat.Mode&unix.S_IFMT == unix.S_IFDIR
		return nil, refused
	}
	// Blocking again, now that it's known to be a regular file, which never blocks anyway.
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func regular(stat *unix.Stat_t) *Refused {
	switch {
	case stat.Mode&unix.S_IFMT != unix.S_IFREG:
		return &Refused{Reason: "is not a regular file"}
	case stat.Nlink != 1:
		return &Refused{Reason: "has another hard link"}
	}
	return nil
}

// create makes a new file in the folder, exclusively, never through a link.
func create(folder *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(folder.Fd()), name,
		unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// write fills a new file and syncs it, removing it if that fails.
func write(folder, file *os.File, fill func(*os.File) error) error {
	err := fill(file)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = unix.Unlinkat(int(folder.Fd()), file.Name(), 0)
	}
	return err
}

// replace writes text to a new dotfile in the folder, created exclusively, and renames it over card.md, so a reader
// sees the old card or the new one, never half of one.
func replace(folder *os.File, text string) error {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	file, err := create(folder, "."+cardFile+"."+hex.EncodeToString(b)+".tmp")
	if err == nil {
		err = write(folder, file, func(f *os.File) error { _, err := f.WriteString(text); return err })
	}
	if err == nil {
		if err = unix.Renameat(int(folder.Fd()), file.Name(), int(folder.Fd()), cardFile); err != nil {
			_ = unix.Unlinkat(int(folder.Fd()), file.Name(), 0)
		}
	}
	if err != nil {
		return fmt.Errorf("can't write the card: %w", err)
	}
	return nil
}

// lock takes the card's lock, created as a dotfile beside it, waiting until the deadline at most.
func lock(folder *os.File, wait func() bool) (*os.File, error) {
	file, err := openFile(folder, lockFile, unix.O_RDWR|unix.O_CREAT, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) || !wait() {
			file.Close()
			if errors.Is(err, unix.EWOULDBLOCK) {
				return nil, errors.New("another write holds its lock; try again")
			}
			return nil, err
		}
	}
}
