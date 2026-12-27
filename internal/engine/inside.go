package engine

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/PierreEbele/sparebox/internal/pack"
)

// ProxyAddr is where package managers find the proxy while tools are installed.
const ProxyAddr = "127.0.0.1:3128"

// Inside runs the commands meant for the inside of a box. ok is false if args is not one of them.
func Inside(args []string) (ok bool, err error) {
	if len(args) == 0 || !strings.HasPrefix(args[0], "box-") {
		return false, nil
	}
	switch args[0] {
	case "box-init":
		if len(args) > 1 {
			l, err := net.Listen("tcp", ProxyAddr)
			if err != nil {
				return true, err
			}
			go forward(l, args[1])
		}
		for { // first process of the box: collect finished ones
			var s syscall.WaitStatus
			if _, err := syscall.Wait4(-1, &s, 0, nil); errors.Is(err, syscall.ECHILD) {
				time.Sleep(time.Second)
			}
		}
	case "box-own": // a new volume: empty, and owned by the one who works in it
		old, err := os.ReadDir(args[1])
		if err != nil {
			return true, err
		}
		for _, f := range old {
			if err := os.RemoveAll(path.Join(args[1], f.Name())); err != nil {
				return true, err
			}
		}
		u, g, _ := strings.Cut(args[2], ":")
		ui, _ := strconv.Atoi(u)
		gi, _ := strconv.Atoi(g)
		return true, os.Chown(args[1], ui, gi)
	case "box-untar":
		return true, pack.ExtractInput(os.Stdin, "/work")
	case "box-tar":
		var have []string
		for _, p := range args[1:] {
			if _, err := os.Lstat(path.Join("/work", p)); err != nil {
				fmt.Fprintf(os.Stderr, "[sparebox] no result named %s\n", p)
				continue
			}
			have = append(have, p)
		}
		return true, pack.Create(os.Stdout, "/work", have, nil)
	case "box-du":
		var n int64
		err := fs.WalkDir(os.DirFS(args[1]), ".", func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // deleted meanwhile
			}
			if i, err := d.Info(); err == nil {
				if s, ok := i.Sys().(*syscall.Stat_t); ok {
					n += s.Blocks * 512
				}
			}
			return nil
		})
		fmt.Println(n >> 20)
		return true, err
	}
	return true, errors.New("unknown command")
}

func forward(l net.Listener, sock string) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			u, err := net.Dial("unix", sock)
			if err != nil {
				return
			}
			defer u.Close()
			go func() { io.Copy(u, c); u.(*net.UnixConn).CloseWrite() }()
			io.Copy(c, u)
		}()
	}
}
