package middlewares

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

type fileCookieStore struct {
	dir string
}

// NewFileCookieStore keeps each jar in a json file in dir, on unix only the user can read it
func NewFileCookieStore(dir string) ICookieStore {
	return &fileCookieStore{
		dir: dir,
	}
}

func (s *fileCookieStore) Load(_ context.Context, jar string) ([]byte, error) {
	root, err := os.OpenRoot(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}
	defer root.Close()

	data, err := root.ReadFile(cookieFileName(jar))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	return data, err
}

func (s *fileCookieStore) Save(_ context.Context, jar string, data []byte) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}

	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()

	// written aside then renamed over the old one, so a crash never leaves half a jar
	name := cookieFileName(jar)
	tmp := name + "." + rand.Text() + ".tmp"

	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}

	if cerr := f.Close(); err == nil {
		err = cerr
	}

	if err == nil {
		err = root.Rename(tmp, name)
	}

	if err != nil {
		root.Remove(tmp)
	}

	return err
}

// file systems take names up to 255 bytes, this leaves room for .json and the tmp suffix in Save
const maxCookieFileName = 200

var windowsDevices = []string{
	"con",
	"prn",
	"aux",
	"nul",
}

// cookieFileName escapes jar to a file name that's safe and unique on any file system. Lowercase
// letters, digits, - and . are kept, the rest becomes %XX, uppercase too for the case insensitive ones.
func cookieFileName(jar string) string {
	if jar == "" {
		return "_default.json"
	}

	var b strings.Builder
	for i := range len(jar) {
		c := jar[i]
		if 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '.' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	name := b.String()

	// windows keeps these names for devices, with any extension
	base, _, _ := strings.Cut(name, ".")
	device := slices.Contains(windowsDevices, base) ||
		len(base) == 4 && (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && '0' <= base[3] && base[3] <= '9'
	if device {
		name = fmt.Sprintf("%%%02X", name[0]) + name[1:]
	}

	// too long for the file system, so it's cut and ends with a hash of jar. ~ is escaped
	// above, so it can't be the name of a jar that wasn't cut
	if len(name) > maxCookieFileName {
		sum := sha256.Sum256([]byte(jar))
		name = name[:maxCookieFileName-1-hex.EncodedLen(len(sum))] + "~" + hex.EncodeToString(sum[:])
	}

	return name + ".json"
}
