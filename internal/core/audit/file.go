package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// File is an append-only JSON Lines audit log. Appends from several
// cnpg-admin processes on one machine are serialized with a file lock.
type File struct {
	Path string
}

// Check makes sure the file can be opened for appending.
func (f *File) Check() error {
	fh, err := f.open()
	if err != nil {
		return err
	}
	return fh.Close()
}

func (f *File) open() (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(f.Path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
}

// Append sets rec.Prev to the hash of the last line and writes rec.
func (f *File) Append(rec *Record) error {
	fh, err := f.open()
	if err != nil {
		return err
	}
	defer fh.Close()
	if err := lock(fh); err != nil {
		return fmt.Errorf("locking %s: %w", f.Path, err)
	}
	defer unlock(fh) //nolint:errcheck // closing releases it too
	last, complete, err := lastLine(fh)
	if err != nil {
		return err
	}
	var out []byte
	if !complete {
		// A crash cut the last write short: end that line so this record
		// stands on its own. Verify reports the damaged line.
		out = append(out, '\n')
	}
	rec.Prev = ""
	if last != nil {
		rec.Prev = Hash(last)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	out = append(append(out, b...), '\n')
	if _, err := fh.Write(out); err != nil {
		return err
	}
	return fh.Sync()
}

// Hash is the chain hash of one line, without its newline.
func Hash(line []byte) string {
	s := sha256.Sum256(line)
	return hex.EncodeToString(s[:])
}

// lastLine returns the file's last line without its newline, nil for an
// empty file, and whether the file ends with a newline.
func lastLine(fh *os.File) ([]byte, bool, error) {
	st, err := fh.Stat()
	if err != nil {
		return nil, true, err
	}
	size := st.Size()
	if size == 0 {
		return nil, true, nil
	}
	const chunk = 4096
	var buf []byte
	for end := size; end > 0; {
		n := min(int64(chunk), end)
		b := make([]byte, n)
		if _, err := fh.ReadAt(b, end-n); err != nil && err != io.EOF {
			return nil, true, err
		}
		buf = append(b, buf...)
		end -= n
		if bytes.IndexByte(buf[:len(buf)-1], '\n') >= 0 {
			break
		}
	}
	complete := buf[len(buf)-1] == '\n'
	body := bytes.TrimSuffix(buf, []byte{'\n'})
	if i := bytes.LastIndexByte(body, '\n'); i >= 0 {
		body = body[i+1:]
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, complete, nil
	}
	return body, complete, nil
}

// Filter picks records. Empty fields match everything.
type Filter struct {
	Since, Until time.Time
	// Action matches a whole action or a prefix ending at a dot, so
	// "database" matches "database.drop".
	Action    string
	Context   string
	Namespace string
	Cluster   string
	// Actor matches the Kubernetes user or the local account, ignoring case.
	Actor string
	// KubeUser, when set, keeps only records by exactly this Kubernetes user.
	KubeUser  string
	Result    string
	Interface string
	// Limit keeps only the newest records; 0 keeps all.
	Limit int
}

// Match reports whether a record passes the filter.
func (f Filter) Match(r Record) bool {
	switch {
	case !f.Since.IsZero() && r.Time.Before(f.Since):
	case !f.Until.IsZero() && r.Time.After(f.Until):
	case f.Action != "" && r.Action != f.Action && !strings.HasPrefix(r.Action, strings.TrimSuffix(f.Action, ".")+"."):
	case f.Context != "" && r.Context != f.Context:
	case f.Namespace != "" && r.Namespace != f.Namespace:
	case f.Cluster != "" && r.Cluster != f.Cluster:
	case f.Actor != "" && !strings.Contains(strings.ToLower(r.Actor.KubeUser+" "+r.Actor.OSUser), strings.ToLower(f.Actor)):
	case f.KubeUser != "" && r.Actor.KubeUser != f.KubeUser:
	case f.Result != "" && r.Result != f.Result:
	case f.Interface != "" && r.Interface != f.Interface:
	default:
		return true
	}
	return false
}

// Read returns the matching records, newest first. A missing file has no
// records. Lines that do not parse are skipped; Verify reports them.
func Read(path string, f Filter) ([]Record, error) {
	fh, err := os.Open(path)
	if os.IsNotExist(err) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	out := []Record{}
	err = scan(fh, func(_ int, line []byte) error {
		var r Record
		if json.Unmarshal(line, &r) == nil && f.Match(r) {
			out = append(out, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Reverse(out)
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

// Report is the result of Verify.
type Report struct {
	Path    string `json:"path"`
	Records int    `json:"records"`
	// Problems lists each line where the chain breaks; empty means intact.
	Problems []string `json:"problems"`
}

// Verify checks every line parses and carries the hash of the line before.
// It cannot tell that lines were cut from the end of the file; keep a copy
// of the last hash elsewhere (cnpg-admin audit verify prints it) for that.
func Verify(path string) (*Report, string, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer fh.Close()
	rep := &Report{Path: path, Problems: []string{}}
	prev := ""
	err = scan(fh, func(n int, line []byte) error {
		rep.Records++
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			rep.Problems = append(rep.Problems, fmt.Sprintf("line %d is not a record (%v)", n, err))
		} else if r.Prev != prev {
			rep.Problems = append(rep.Problems, fmt.Sprintf("line %d does not follow line %d: it was edited, removed or inserted", n, n-1))
		}
		prev = Hash(line)
		return nil
	})
	return rep, prev, err
}

func scan(r io.Reader, each func(n int, line []byte) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	n := 0
	for sc.Scan() {
		n++
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		if err := each(n, sc.Bytes()); err != nil {
			return err
		}
	}
	return sc.Err()
}
