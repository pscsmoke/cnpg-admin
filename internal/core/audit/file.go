package audit

import (
	"bufio"
	"bytes"
	"crypto/hmac"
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
	// Key, when set, signs every record with HMAC-SHA256. The hash chain
	// alone only shows careless edits: anyone who can write the file can
	// change a record and recompute every hash after it. With a key kept
	// somewhere the file's writers cannot read (a Kubernetes Secret, a
	// root-owned file), they cannot produce a valid record at all.
	Key []byte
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
	_, err := f.append(rec)
	return err
}

// append is Append, and returns the hash of the line it wrote.
func (f *File) append(rec *Record) (string, error) {
	fh, err := f.open()
	if err != nil {
		return "", err
	}
	defer fh.Close()
	if err := lock(fh); err != nil {
		return "", fmt.Errorf("locking %s: %w", f.Path, err)
	}
	defer unlock(fh) //nolint:errcheck // closing releases it too
	last, complete, err := lastLine(fh)
	if err != nil {
		return "", err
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
	rec.MAC = ""
	b, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	if len(f.Key) > 0 {
		b = sign(b, f.Key)
	}
	out = append(append(out, b...), '\n')
	if _, err := fh.Write(out); err != nil {
		return "", err
	}
	return Hash(b), fh.Sync()
}

// A signed line is the unsigned line with ,"mac":"<64 hex digits>" put
// before its closing brace. The MAC covers the unsigned line, which holds
// the hash of the line before, so a signed record is also bound to its
// place in the file.
const macField = `,"mac":"`

const macLen = len(macField) + sha256.Size*2 + len(`"`)

func mac(unsigned, key []byte) string {
	h := hmac.New(sha256.New, key)
	h.Write(unsigned)
	return hex.EncodeToString(h.Sum(nil))
}

func sign(unsigned, key []byte) []byte {
	out := append([]byte(nil), unsigned[:len(unsigned)-1]...)
	out = append(out, macField...)
	out = append(out, mac(unsigned, key)...)
	return append(out, '"', '}')
}

// signature splits a line into the unsigned line and its MAC; ok is false
// for a line that carries none.
func signature(line []byte) (unsigned []byte, sig string, ok bool) {
	n := len(line) - macLen - 1
	if n < 1 || line[len(line)-1] != '}' || !bytes.HasPrefix(line[n:], []byte(macField)) || line[len(line)-2] != '"' {
		return nil, "", false
	}
	unsigned = append(append([]byte(nil), line[:n]...), '}')
	return unsigned, string(line[n+len(macField) : len(line)-2]), true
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
// records. Lines that do not parse are skipped; Verify reports them. An
// action's two lines (Started, then its outcome) come back as one record:
// the outcome, or the Started line alone when no outcome was written.
func Read(path string, f Filter) ([]Record, error) {
	fh, err := os.Open(path)
	if os.IsNotExist(err) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	all := []Record{}
	started := map[string]int{} // ID of a Started record -> its index in all
	err = scan(fh, func(_ int, line []byte) error {
		var r Record
		if json.Unmarshal(line, &r) != nil {
			return nil
		}
		if i, ok := started[r.ID]; ok && r.ID != "" && r.Result != Started {
			all[i] = r
			delete(started, r.ID)
			return nil
		}
		if r.Result == Started && r.ID != "" {
			started[r.ID] = len(all)
		}
		all = append(all, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := []Record{}
	for _, r := range all {
		if f.Match(r) {
			out = append(out, r)
		}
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
	// Signed counts the lines carrying a signature. With a key, each was
	// checked; without one, Notes says they were not.
	Signed int `json:"signed"`
	// Unfinished lists actions that have a Started line and no outcome.
	Unfinished []string `json:"unfinished"`
	// Problems lists each line where the chain breaks or a signature is
	// wrong or missing; empty means intact.
	Problems []string `json:"problems"`
	// Notes says what could not be checked.
	Notes []string `json:"notes"`
}

// Verify checks every line parses and carries the hash of the line before.
// With key it also checks each line's signature, and that no unsigned line
// follows a signed one; without the key the chain alone is checked, which
// someone able to write the file can recompute. Neither can tell that
// lines were cut from the end of the file: compare the last hash with a
// copy kept elsewhere (cnpg-admin audit verify prints it), or check the
// file against the cluster's Events with CheckAnchors.
func Verify(path string, key []byte) (*Report, string, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer fh.Close()
	rep := &Report{Path: path, Problems: []string{}, Notes: []string{}, Unfinished: []string{}}
	prev := ""
	unsigned, firstSigned := 0, 0
	open := map[string]string{} // ID of a Started record -> its title
	var order []string
	err = scan(fh, func(n int, line []byte) error {
		rep.Records++
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			rep.Problems = append(rep.Problems, fmt.Sprintf("line %d is not a record (%v)", n, err))
		} else {
			if r.Prev != prev {
				rep.Problems = append(rep.Problems, fmt.Sprintf("line %d does not follow line %d: it was edited, removed or inserted", n, n-1))
			}
			if r.Result == Started {
				open[r.ID] = fmt.Sprintf("line %d: %s (%s, %s)", n, r.Title, r.Actor, r.Time.Format(time.RFC3339))
				order = append(order, r.ID)
			} else {
				delete(open, r.ID)
			}
		}
		body, sig, signed := signature(line)
		switch {
		case signed:
			rep.Signed++
			if firstSigned == 0 {
				firstSigned = n
			}
			if len(key) > 0 && !hmac.Equal([]byte(sig), []byte(mac(body, key))) {
				rep.Problems = append(rep.Problems, fmt.Sprintf("line %d has a wrong signature: it was edited, or written with another key", n))
			}
		case firstSigned > 0:
			rep.Problems = append(rep.Problems, fmt.Sprintf("line %d is not signed, though signing began at line %d: it was written without the key", n, firstSigned))
		default:
			unsigned++
		}
		prev = Hash(line)
		return nil
	})
	for _, id := range order {
		if t, ok := open[id]; ok {
			rep.Unfinished = append(rep.Unfinished, t)
			delete(open, id)
		}
	}
	switch {
	case rep.Signed > 0 && len(key) == 0:
		rep.Notes = append(rep.Notes, fmt.Sprintf("%d record(s) are signed but no key was given, so their signatures were not checked", rep.Signed))
	case rep.Signed == 0 && rep.Records > 0:
		rep.Notes = append(rep.Notes, "no record is signed: someone able to write this file could change it and recompute the chain; set an audit key to sign records")
	}
	if rep.Signed > 0 && unsigned > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("the first %d record(s) were written before signing began and are covered by the chain only", unsigned))
	}
	return rep, prev, err
}

// Anchor is what a Kubernetes Event says about the file: an action's ID
// and the hash of its Started line.
type Anchor struct {
	ID    string
	Chain string
	// Where names the Event, for messages.
	Where string
}

// CheckAnchors compares the file with anchors read from Kubernetes Events
// (ListEvents). Events are stored by the API server, so someone who
// rewrote or cut the file cannot make them agree. It returns one problem
// per anchor whose action is missing from the file or whose Started line
// differs, and how many anchors matched.
func CheckAnchors(path string, anchors []Anchor) (problems []string, matched int, err error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer fh.Close()
	chains := map[string]string{}
	err = scan(fh, func(_ int, line []byte) error {
		var r Record
		if json.Unmarshal(line, &r) == nil && r.Result == Started {
			chains[r.ID] = Hash(line)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	problems = []string{}
	for _, a := range anchors {
		if a.ID == "" || a.Chain == "" {
			continue // written before anchors existed, or by another file's owner
		}
		switch got, ok := chains[a.ID]; {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s records action %s, which is not in this file: it was removed, or was recorded in another file", a.Where, a.ID))
		case got != a.Chain:
			problems = append(problems, fmt.Sprintf("%s does not match action %s in this file: the file was changed at or before it", a.Where, a.ID))
		default:
			matched++
		}
	}
	return problems, matched, nil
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
