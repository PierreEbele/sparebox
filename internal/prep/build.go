package prep

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/PierreEbele/sparebox/internal/engine"
)

const limit = 30 * time.Minute

// Build installs the tools on top of base and saves the result as tag.
func Build(ctx context.Context, e *engine.Engine, r Recipe, base, tag, name, dir string, cpus float64, mem int64, log io.Writer) error {
	ctx, stop := context.WithTimeout(ctx, limit)
	defer stop()
	run := filepath.Join(dir, "proxy")
	if err := os.MkdirAll(run, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(run)
	l, err := net.Listen("unix", filepath.Join(run, "s"))
	if err != nil {
		return err
	}
	if err := os.Chmod(filepath.Join(run, "s"), 0o666); err != nil {
		return err
	}
	srv := &http.Server{Handler: Proxy(), ReadHeaderTimeout: 20 * time.Second}
	go srv.Serve(l)
	defer srv.Close()
	defer e.Remove(name)
	if err := e.StartPrep(ctx, engine.Box{Name: name, Image: base, CPUs: cpus, MemoryMB: mem}, run); err != nil {
		return err
	}
	p := "http://" + engine.ProxyAddr
	env := []string{"http_proxy=" + p, "https_proxy=" + p, "HTTP_PROXY=" + p, "HTTPS_PROXY=" + p, "HOME=/root"}
	var out tail // long and useless, unless something fails
	code, err := e.Exec(ctx, name, env, nil, &out, &out, "sh", "-c", r.script())
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		return err
	}
	if code != 0 {
		fmt.Fprintf(log, "%s\n", out.b)
		return fmt.Errorf("installing the tools failed with code %d", code)
	}
	return e.Commit(ctx, name, tag)
}

// tail keeps the end of what is written to it.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if n := len(t.b) - 4000; n > 0 {
		t.b = append(t.b[:0], t.b[n:]...)
	}
	return len(p), nil
}
