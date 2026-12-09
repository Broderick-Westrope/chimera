// Package gocache is a GOCACHEPROG for the go command that reads the user's
// build cache without writing to it. Everything the go command stores goes
// to a scratch directory instead, which Chimera deletes after a run, so
// compiling a package once per mutant doesn't fill the user's disk.
package gocache

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Environment variables the cache program reads: the user's GOCACHE to read
// from, and the scratch directory to keep new entries in.
const (
	EnvRead = "CHIMERACACHE_READ"
	EnvDir  = "CHIMERACACHE_DIR"
)

// Command is the subcommand of chimera that serves the protocol.
const Command = "cacheprog"

type request struct {
	ID       int64
	Command  string
	ActionID []byte `json:",omitempty"`
	OutputID []byte `json:",omitempty"`
	BodySize int64  `json:",omitempty"`
}

type response struct {
	ID            int64
	Err           string     `json:",omitempty"`
	KnownCommands []string   `json:",omitempty"`
	Miss          bool       `json:",omitempty"`
	OutputID      []byte     `json:",omitempty"`
	Size          int64      `json:",omitempty"`
	Time          *time.Time `json:",omitempty"`
	DiskPath      string     `json:",omitempty"`
}

// Serve answers the go command's requests from r on w until it asks to
// close. Gets look in dir and then in base, the user's cache; puts go to dir.
func Serve(r io.Reader, w io.Writer, base, dir string) error {
	out := bufio.NewWriter(w)
	enc := json.NewEncoder(out)
	send := func(resp response) error {
		if err := enc.Encode(resp); err != nil {
			return err
		}
		return out.Flush()
	}
	if err := send(response{KnownCommands: []string{"get", "put", "close"}}); err != nil {
		return err
	}
	dec := json.NewDecoder(bufio.NewReader(r))
	for {
		var req request
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read request: %w", err)
		}
		var resp response
		switch req.Command {
		case "get":
			resp = get(base, dir, req.ActionID)
		case "put":
			var body []byte
			if req.BodySize > 0 {
				if err := dec.Decode(&body); err != nil {
					return fmt.Errorf("read the body of put %d: %w", req.ID, err)
				}
			}
			resp = put(dir, req.ActionID, req.OutputID, body)
		case "close":
			return send(response{ID: req.ID})
		default:
			resp = response{Err: "unknown command " + req.Command}
		}
		resp.ID = req.ID
		if err := send(resp); err != nil {
			return err
		}
	}
}

// entry is an action's index entry, in the go command's on-disk format:
// "v1 <hex action> <hex output> <size padded to 20> <unixnano padded to 20>\n".
type entry struct {
	output []byte
	size   int64
	time   time.Time
}

func fileName(dir string, id []byte, kind string) string {
	h := hex.EncodeToString(id)
	return filepath.Join(dir, h[:2], h+"-"+kind)
}

func readEntry(dir string, action []byte) (entry, bool) {
	if len(action) == 0 {
		return entry{}, false
	}
	data, err := os.ReadFile(fileName(dir, action, "a"))
	if err != nil {
		return entry{}, false
	}
	fields := strings.Fields(string(data))
	if len(fields) != 5 || fields[0] != "v1" || fields[1] != hex.EncodeToString(action) {
		return entry{}, false
	}
	output, err := hex.DecodeString(fields[2])
	if err != nil {
		return entry{}, false
	}
	size, err1 := strconv.ParseInt(fields[3], 10, 64)
	nanos, err2 := strconv.ParseInt(fields[4], 10, 64)
	if err1 != nil || err2 != nil {
		return entry{}, false
	}
	return entry{output: output, size: size, time: time.Unix(0, nanos)}, true
}

func get(base, dir string, action []byte) response {
	for _, from := range []string{dir, base} {
		if from == "" {
			continue
		}
		e, ok := readEntry(from, action)
		if !ok {
			continue
		}
		path, ok := output(from, dir, e)
		if !ok {
			continue
		}
		t := e.time
		return response{OutputID: e.output, Size: e.size, Time: &t, DiskPath: path}
	}
	return response{Miss: true}
}

// output is a path to the entry's body that stays put until the run ends: a
// hard link into dir when the body is in the user's cache, so the user's go
// command trimming its cache can't remove it mid-build.
func output(from, dir string, e entry) (string, bool) {
	src := fileName(from, e.output, "d")
	info, err := os.Stat(src)
	if err != nil {
		if e.size != 0 {
			return "", false
		}
		// The go command doesn't always write a file for an empty body.
		return writeFile(fileName(dir, e.output, "d"), nil)
	}
	if info.Size() != e.size {
		return "", false
	}
	if from == dir {
		return src, true
	}
	dst := fileName(dir, e.output, "d")
	if _, err := os.Stat(dst); err == nil {
		return dst, true
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
		if err := os.Link(src, dst); err == nil || errors.Is(err, os.ErrExist) {
			return dst, true
		}
	}
	return src, true
}

func put(dir string, action, outputID, body []byte) response {
	path, ok := writeFile(fileName(dir, outputID, "d"), body)
	if !ok {
		return response{Err: "write the body of " + hex.EncodeToString(outputID)}
	}
	line := fmt.Sprintf("v1 %x %x %20d %20d\n", action, outputID, len(body), time.Now().UnixNano())
	if _, ok := writeFile(fileName(dir, action, "a"), []byte(line)); !ok {
		return response{Err: "write the entry of " + hex.EncodeToString(action)}
	}
	return response{DiskPath: path}
}

// writeFile writes data to path through a temporary file and a rename, so a
// concurrent reader never sees half of it.
func writeFile(path string, data []byte) (string, bool) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", false
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return "", false
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil || os.Rename(f.Name(), path) != nil {
		os.Remove(f.Name())
		return "", false
	}
	return path, true
}
