package engine

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// RotateSize is the pack rotation threshold (spec §3.3): a member that would
// carry the current pack past it starts a new pack. A member is never split;
// an oversize member goes alone into a fresh pack.
const RotateSize = 64 << 20

// Place is where one member landed: packs/<Pack>.gz, bytes [Off, Off+Len).
type Place struct{ Pack, Off, Len int64 }

// packWriter appends members to the pack series under dir (<data>/packs).
type packWriter struct {
	fs     FS
	dir    string
	rotate int64
}

func packPath(dir string, pack int64) string {
	return filepath.Join(dir, fmt.Sprintf("%d.gz", pack))
}

// write appends members, in order, at the committed end (pack, size) of the
// current pack, rotating per RotateSize, and returns where each landed and
// the new (pack, size). The protocol is spec §3.3 step 3: pwrite at the
// committed size (never O_APPEND), ftruncate each pack to the end of its last
// member (trimming any crash residue past the old size), fsync every pack
// written, and fsync packs/ after creating a file. A size of 0 means the
// current pack has no committed member, so it is (re)created with O_TRUNC,
// which also empties a crash's orphan. Nothing here is visible to readers
// until the caller's transaction commits the returned places.
func (w *packWriter) write(pack, size int64, members [][]byte) (places []Place, newPack, newSize int64, err error) {
	var (
		cur     File
		touched []File
		created bool
	)
	defer func() {
		for _, f := range touched {
			if cerr := f.Close(); cerr != nil && err == nil {
				err = cerr
			}
		}
	}()
	if size == 0 {
		cur, err = w.fs.Create(packPath(w.dir, pack))
		created = true
	} else {
		cur, err = w.fs.OpenRW(packPath(w.dir, pack))
	}
	if err != nil {
		return nil, 0, 0, fmt.Errorf("pack %d: %w", pack, err)
	}
	touched = append(touched, cur)
	off := size
	places = make([]Place, 0, len(members))
	for _, m := range members {
		n := int64(len(m))
		if off > 0 && off+n > w.rotate {
			if err := cur.Truncate(off); err != nil {
				return nil, 0, 0, fmt.Errorf("pack %d: %w", pack, err)
			}
			pack++
			if cur, err = w.fs.Create(packPath(w.dir, pack)); err != nil {
				return nil, 0, 0, fmt.Errorf("pack %d: %w", pack, err)
			}
			touched = append(touched, cur)
			created = true
			off = 0
		}
		if _, err := cur.WriteAt(m, off); err != nil {
			return nil, 0, 0, fmt.Errorf("pack %d: %w", pack, err)
		}
		places = append(places, Place{Pack: pack, Off: off, Len: n})
		off += n
	}
	if err := cur.Truncate(off); err != nil {
		return nil, 0, 0, fmt.Errorf("pack %d: %w", pack, err)
	}
	for _, f := range touched {
		if err := f.Sync(); err != nil {
			return nil, 0, 0, err
		}
	}
	if created {
		if err := w.fs.SyncDir(w.dir); err != nil {
			return nil, 0, 0, err
		}
	}
	return places, pack, off, nil
}

// readMember returns the raw gzip member at packs/<pack>.gz [off, off+n),
// opening the pack read-only. A short read is an error: a committed place
// always lies inside its pack.
func readMember(dir string, pack, off, n int64) ([]byte, error) {
	if off < 0 || n <= 0 {
		return nil, fmt.Errorf("pack %d: invalid member range [%d, +%d)", pack, off, n)
	}
	f, err := os.Open(packPath(dir, pack))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, off); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("pack %d offset %d: %w", pack, off, err)
	}
	return b, nil
}

// memberISize is a gzip member's ISIZE trailer — its last 4 bytes, the
// uncompressed length mod 2^32 — which is the cb unit (spec §3.4).
func memberISize(m []byte) (int64, error) {
	if len(m) < 4 {
		return 0, fmt.Errorf("member of %d bytes has no gzip trailer", len(m))
	}
	return int64(binary.LittleEndian.Uint32(m[len(m)-4:])), nil
}
