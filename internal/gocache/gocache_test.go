package gocache_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gocache"
)

type request struct {
	ID       int64
	Command  string
	ActionID []byte `json:",omitempty"`
	OutputID []byte `json:",omitempty"`
	BodySize int64  `json:",omitempty"`
}

type response struct {
	ID            int64
	Err           string
	KnownCommands []string
	Miss          bool
	OutputID      []byte
	Size          int64
	Time          *time.Time
	DiskPath      string
}

// client talks to Serve over pipes the way the go command does.
type client struct {
	t    *testing.T
	reqs *io.PipeWriter
	enc  *json.Encoder
	dec  *json.Decoder
	done chan error
	next int64
}

func start(t *testing.T, bases []string, dir string) *client {
	t.Helper()
	reqR, reqW := io.Pipe()
	respR, respW := io.Pipe()
	c := &client{t: t, reqs: reqW, enc: json.NewEncoder(reqW), dec: json.NewDecoder(respR), done: make(chan error, 1)}
	go func() {
		err := gocache.Serve(reqR, respW, bases, dir)
		respW.Close()
		c.done <- err
	}()
	var hello response
	if err := c.dec.Decode(&hello); err != nil {
		t.Fatalf("read the known commands: %v", err)
	}
	if strings.Join(hello.KnownCommands, ",") != "get,put,close" {
		t.Fatalf("known commands = %v", hello.KnownCommands)
	}
	t.Cleanup(func() { reqW.Close() })
	return c
}

func (c *client) send(req request, body []byte) response {
	c.t.Helper()
	c.next++
	req.ID = c.next
	if err := c.enc.Encode(req); err != nil {
		c.t.Fatal(err)
	}
	if req.BodySize > 0 {
		if err := c.enc.Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	var resp response
	if err := c.dec.Decode(&resp); err != nil {
		c.t.Fatalf("read the response to %s: %v", req.Command, err)
	}
	if resp.ID != req.ID {
		c.t.Fatalf("response ID %d, want %d", resp.ID, req.ID)
	}
	return resp
}

func (c *client) put(action, output, body []byte) response {
	c.t.Helper()
	return c.send(request{Command: "put", ActionID: action, OutputID: output, BodySize: int64(len(body))}, body)
}

func (c *client) get(action []byte) response {
	c.t.Helper()
	return c.send(request{Command: "get", ActionID: action}, nil)
}

func (c *client) wait() error {
	c.t.Helper()
	select {
	case err := <-c.done:
		return err
	case <-time.After(10 * time.Second):
		c.t.Fatal("Serve didn't return")
		return nil
	}
}

func id(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}

func path(dir string, id []byte, kind string) string {
	h := hex.EncodeToString(id)
	return filepath.Join(dir, h[:2], h+"-"+kind)
}

// writeEntry writes an index entry into a cache directory in the go
// command's format.
func writeEntry(t *testing.T, dir string, action, output []byte, size int64) {
	t.Helper()
	p := path(dir, action, "a")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf("v1 %x %x %20d %20d\n", action, output, size, time.Now().UnixNano())
	if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeBody(t *testing.T, dir string, output, body []byte) {
	t.Helper()
	p := path(dir, output, "d")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readHit(t *testing.T, resp response, output []byte, body string) string {
	t.Helper()
	if resp.Err != "" || resp.Miss {
		t.Fatalf("got %+v, want a hit", resp)
	}
	if !bytes.Equal(resp.OutputID, output) || resp.Size != int64(len(body)) || resp.Time == nil {
		t.Fatalf("got %+v, want output %x of %d bytes", resp, output, len(body))
	}
	data, err := os.ReadFile(resp.DiskPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != body {
		t.Fatalf("body = %q, want %q", data, body)
	}
	return resp.DiskPath
}

func TestPutThenGet(t *testing.T) {
	tests := map[string]string{
		"body":       "hello",
		"empty body": "",
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			c := start(t, nil, dir)
			resp := c.put(id("a"), id("o"), []byte(body))
			if resp.Err != "" || resp.DiskPath == "" {
				t.Fatalf("put: %+v", resp)
			}
			got := readHit(t, c.get(id("a")), id("o"), body)
			if !strings.HasPrefix(got, dir+string(filepath.Separator)) {
				t.Errorf("disk path %s isn't in %s", got, dir)
			}
		})
	}
}

func TestMisses(t *testing.T) {
	tests := map[string]func(t *testing.T, base string){
		"no entry": func(t *testing.T, base string) {},
		"corrupt index": func(t *testing.T, base string) {
			p := path(base, id("a"), "a")
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("v1 not an entry\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"short output in the index": func(t *testing.T, base string) {
			writeEntry(t, base, id("a"), []byte{1, 2, 3}, 0)
		},
		"body is a directory": func(t *testing.T, base string) {
			writeEntry(t, base, id("a"), id("o"), 0)
			if err := os.MkdirAll(path(base, id("o"), "d"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"no body file": func(t *testing.T, base string) {
			writeEntry(t, base, id("a"), id("o"), 0)
		},
		"body of the wrong size": func(t *testing.T, base string) {
			writeEntry(t, base, id("a"), id("o"), 4)
			writeBody(t, base, id("o"), []byte("hello"))
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			setup(t, base)
			c := start(t, []string{base}, t.TempDir())
			if resp := c.get(id("a")); !resp.Miss || resp.Err != "" {
				t.Errorf("got %+v, want a miss", resp)
			}
		})
	}
}

func TestHitFromBaseIsLinkedIntoDir(t *testing.T) {
	base := t.TempDir()
	writeEntry(t, base, id("a"), id("o"), 5)
	writeBody(t, base, id("o"), []byte("hello"))
	dir := t.TempDir()
	c := start(t, []string{t.TempDir(), base}, dir)
	got := readHit(t, c.get(id("a")), id("o"), "hello")
	if !strings.HasPrefix(got, dir+string(filepath.Separator)) {
		t.Fatalf("disk path %s isn't in %s", got, dir)
	}
	inDir, err := os.Stat(got)
	if err != nil {
		t.Fatal(err)
	}
	inBase, err := os.Stat(path(base, id("o"), "d"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(inDir, inBase) {
		t.Error("the body in dir isn't a link to the base's")
	}
	if _, err := os.Stat(path(base, id("a"), "a")); err != nil {
		t.Errorf("the base's entry is gone: %v", err)
	}
}

func TestBadRequests(t *testing.T) {
	tests := map[string]struct {
		req  request
		body []byte
		want string
	}{
		"get with a short action": {req: request{Command: "get", ActionID: []byte{1, 2, 3}}, want: "action ID"},
		"get with no action":      {req: request{Command: "get"}, want: "action ID"},
		"put with a short output": {req: request{Command: "put", ActionID: id("a"), OutputID: []byte{1}, BodySize: 1}, body: []byte("x"), want: "output ID"},
		"put with a short action": {req: request{Command: "put", ActionID: []byte{}, OutputID: id("o"), BodySize: 1}, body: []byte("x"), want: "action ID"},
		"unknown command":         {req: request{Command: "fly"}, want: "unknown command fly"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			c := start(t, nil, t.TempDir())
			if resp := c.send(tc.req, tc.body); !strings.Contains(resp.Err, tc.want) {
				t.Errorf("err = %q, want it to mention %q", resp.Err, tc.want)
			}
			// The connection still works.
			if resp := c.get(id("a")); !resp.Miss {
				t.Errorf("get after the bad request: %+v", resp)
			}
		})
	}
}

func TestPutErrorSaysWhy(t *testing.T) {
	dir := t.TempDir()
	c := start(t, nil, dir)
	// A file where the body's directory goes makes the write fail.
	if err := os.WriteFile(filepath.Dir(path(dir, id("o"), "d")), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	resp := c.put(id("a"), id("o"), []byte("x"))
	if !strings.Contains(resp.Err, "not a directory") && !strings.Contains(resp.Err, "file exists") {
		t.Errorf("err = %q, want the cause", resp.Err)
	}
}

func TestEnd(t *testing.T) {
	t.Run("close", func(t *testing.T) {
		c := start(t, nil, t.TempDir())
		if resp := c.send(request{Command: "close"}, nil); resp.Err != "" {
			t.Fatalf("close: %+v", resp)
		}
		if err := c.wait(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("EOF", func(t *testing.T) {
		c := start(t, nil, t.TempDir())
		c.reqs.Close()
		if err := c.wait(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestScratchDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		dir  string
		want string
	}{
		"unset":            {dir: "", want: gocache.EnvDir},
		"relative":         {dir: "scratch", want: "absolute"},
		"can't be created": {dir: filepath.Join(file, "scratch"), want: "create"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			err := gocache.Serve(strings.NewReader(""), io.Discard, nil, tc.dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	t.Run("created", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "a", "b")
		if err := gocache.Serve(strings.NewReader(""), io.Discard, nil, dir); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Errorf("scratch dir not created: %v", err)
		}
	})
}
