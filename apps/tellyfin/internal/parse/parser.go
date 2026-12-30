package parse

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
)

// Parser owns the Python child. It is safe for concurrent use; calls are handled one at a time.
type Parser struct {
	python string
	log    *slog.Logger

	mu    sync.Mutex
	child *child
	next  uint64
}

type child struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	lines chan []byte // stdout lines; closed when the process exits
}

// New returns a parser that runs python (e.g. "python3", which must have guessit installed).
// The child starts on the first Parse.
func New(python string, log *slog.Logger) *Parser {
	return &Parser{python: python, log: log.With("component", "parse")}
}

// Parse reads one release name; caption is used when the name is cut short or missing.
func (p *Parser) Parse(ctx context.Context, name, caption string) (Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.child == nil {
		c, err := p.start()
		if err != nil {
			return Result{}, err
		}
		p.child = c
	}
	p.next++
	res, err := p.call(ctx, request{ID: p.next, Name: name, Caption: caption})
	if err != nil && !errors.Is(err, errParse) {
		p.stopLocked() // the child is dead, hung or out of step: start a fresh one next time
	}
	return res, err
}

// Close stops the child.
func (p *Parser) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked()
}

// errParse is guessit failing on one name; the child itself is fine.
var errParse = errors.New("parse")

func (p *Parser) call(ctx context.Context, req request) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()

	line, _ := json.Marshal(req)
	if _, err := p.child.stdin.Write(append(line, '\n')); err != nil {
		return Result{}, fmt.Errorf("parse: write to parser: %w", err)
	}
	for {
		resp, err := p.child.read(ctx)
		if err != nil {
			return Result{}, err
		}
		if resp.ID != req.ID {
			continue // a late answer to an earlier, timed-out call
		}
		if resp.Error != "" || resp.Result == nil {
			return Result{}, fmt.Errorf("%w %q: %s", errParse, req.Name, resp.Error)
		}
		return *resp.Result, nil
	}
}

func (p *Parser) start() (*child, error) {
	cmd := exec.Command(p.python, "-I", "-u", "-c", script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = logWriter{p.log}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("parse: start %s: %w", p.python, err)
	}
	c := &child{cmd: cmd, stdin: stdin, lines: make(chan []byte, 1)}
	go c.scan(stdout)

	ctx, cancel := context.WithTimeout(context.Background(), CallTimeout*3) // guessit's first load is slow
	defer cancel()
	if resp, err := c.read(ctx); err != nil || !resp.Ready {
		c.stop()
		return nil, fmt.Errorf("parse: parser did not start (is guessit installed for %s?): %v", p.python, err)
	}
	p.log.Debug("parser started", "pid", cmd.Process.Pid)
	return c, nil
}

func (p *Parser) stopLocked() {
	if p.child != nil {
		p.child.stop()
		p.child = nil
	}
}

func (c *child) scan(stdout io.Reader) {
	s := bufio.NewScanner(stdout)
	s.Buffer(make([]byte, 64*1024), 1<<20)
	for s.Scan() {
		c.lines <- append([]byte(nil), s.Bytes()...)
	}
	close(c.lines)
}

func (c *child) read(ctx context.Context) (response, error) {
	select {
	case <-ctx.Done():
		return response{}, fmt.Errorf("parse: parser did not answer: %w", ctx.Err())
	case line, ok := <-c.lines:
		if !ok {
			return response{}, errors.New("parse: parser exited")
		}
		var r response
		if err := json.Unmarshal(line, &r); err != nil {
			return response{}, fmt.Errorf("parse: bad line from parser: %w", err)
		}
		return r, nil
	}
}

func (c *child) stop() {
	_ = c.stdin.Close()
	_ = c.cmd.Process.Kill()
	go func() { _ = c.cmd.Wait() }()
}

// logWriter sends the child's stderr (Python warnings, tracebacks) to the log.
type logWriter struct{ log *slog.Logger }

func (w logWriter) Write(b []byte) (int, error) {
	w.log.Warn("parser stderr", "text", string(b))
	return len(b), nil
}
