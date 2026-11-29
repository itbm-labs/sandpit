// Command fsbench is the file workload of the benchmarks of the e2e suite
// (test/e2e/bench_test.go). The benchmarks copy it into a sandbox with
// sandpit cp and run it there with sandpit exec. They also run it on the
// host, for the host baseline. fsbench measures the time of each operation
// itself, so the time of sandpit exec is not in the result.
//
// Usage:
//
//	fsbench run -op OP -dir DIR [-seed N] [-size BYTES] [-files N] [-keep]
//	fsbench stat-server DIR
//	fsbench inotify-server DIR
//
// run does one operation in the folder DIR/fsbench-OP, and writes one JSON
// line: {"op":OP,"ns":TIME,"bytes":BYTES,"files":FILES}. The operations
// are:
//
//   - seqwrite: write a file of -size bytes in blocks of 1 MiB, then fsync
//     and close it.
//   - seqread: read the file of seqwrite. Before the timed part, fsbench
//     writes the file, calls fsync, and asks the kernel to drop the file
//     from its page cache (POSIX_FADV_DONTNEED). A kernel can ignore this,
//     and the host can still have the data in its page cache.
//   - untar: extract a tar archive of -files small files from memory.
//   - walk: list all folders of the extracted tree and get the attributes
//     of each entry (lstat).
//   - rm: remove the extracted tree.
//
// For walk and rm, fsbench first extracts the tree; this part is not timed.
// The data comes from a random generator with the fixed -seed, so each run
// writes the same bytes and the same tree: 100 files in each folder, each
// file 0 to 4095 bytes. At the end, run removes its folder, also when it
// fails, unless -keep is given.
//
// stat-server and inotify-server measure how fast a guest sees a change
// that the host makes in DIR. They read one file name on each line of
// standard input. For each name, they write "wait NAME" when they are
// ready. The host then makes the file DIR/NAME. stat-server writes
// "seen NAME" when lstat finds the file; it calls lstat each millisecond.
// inotify-server watches DIR with inotify, and writes "event NAME MASK"
// for the first event of the file. Both write "timeout NAME" after 30
// seconds. They stop at the end of the input.
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// blockSize is the size of each write and read of seqwrite and seqread.
	blockSize = 1 << 20
	// patternSize is the size of the random data that seqwrite writes again
	// and again.
	patternSize = 8 << 20
	// filesPerDir is the number of files in each folder of the tree.
	filesPerDir = 100
	// maxFileSize is one more than the largest file of the tree.
	maxFileSize = 4096
	// waitTimeout limits the wait of the servers for one file.
	waitTimeout = 30 * time.Second
	// statInterval is the time between two lstat calls of stat-server.
	statInterval = time.Millisecond
)

// result is the output of run.
type result struct {
	Op    string `json:"op"`
	NS    int64  `json:"ns"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = runCmd(os.Args[2:])
	case "stat-server":
		err = serve(os.Args[2:], newStatWaiter)
	case "inotify-server":
		err = serve(os.Args[2:], newInotifyWaiter)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fsbench:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: fsbench run -op OP -dir DIR [-seed N] [-size BYTES] [-files N] [-keep]")
	fmt.Fprintln(os.Stderr, "       fsbench stat-server DIR")
	fmt.Fprintln(os.Stderr, "       fsbench inotify-server DIR")
	os.Exit(2)
}

func runCmd(args []string) error {
	fl := flag.NewFlagSet("run", flag.ContinueOnError)
	op := fl.String("op", "", "seqwrite, seqread, untar, walk or rm")
	dir := fl.String("dir", "", "the folder to work in")
	seed := fl.Uint64("seed", 1, "the seed of the random data")
	size := fl.Int64("size", 256<<20, "the file size of seqwrite and seqread, in bytes")
	files := fl.Int("files", 20000, "the number of files of untar, walk and rm")
	keep := fl.Bool("keep", false, "keep the work folder")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *dir == "" || fl.NArg() != 0 || *size <= 0 || *files <= 0 {
		return errors.New("run needs -op and -dir, a -size and -files above 0, and no other arguments")
	}
	work := filepath.Join(*dir, "fsbench-"+*op)
	// A failed run can leave its folder.
	if err := os.RemoveAll(work); err != nil {
		return err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	if !*keep {
		defer os.RemoveAll(work)
	}
	rng := rand.New(rand.NewPCG(*seed, *seed^0x9e3779b97f4a7c15))
	var r result
	var err error
	switch *op {
	case "seqwrite":
		r, err = seqWrite(rng, filepath.Join(work, "data"), *size)
	case "seqread":
		r, err = seqRead(rng, filepath.Join(work, "data"), *size)
	case "untar":
		r, err = untar(makeTar(rng, *files), work)
	case "walk":
		if _, err = untar(makeTar(rng, *files), work); err == nil {
			r, err = walk(work)
		}
	case "rm":
		if _, err = untar(makeTar(rng, *files), work); err == nil {
			r, err = remove(work)
		}
	default:
		return fmt.Errorf("unknown operation %q", *op)
	}
	if err != nil {
		return err
	}
	r.Op = *op
	return json.NewEncoder(os.Stdout).Encode(r)
}

// pattern returns patternSize bytes of random data.
func pattern(rng *rand.Rand) []byte {
	b := make([]byte, patternSize)
	for i := 0; i < len(b); i += 8 {
		v := rng.Uint64()
		for j := range 8 {
			b[i+j] = byte(v >> (8 * j))
		}
	}
	return b
}

// writeFile writes size bytes of p again and again to the file at path,
// then calls fsync and closes the file.
func writeFile(path string, p []byte, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	var off int64
	for off < size {
		n := min(int64(blockSize), size-off)
		start := off % int64(len(p))
		if start+n > int64(len(p)) {
			start = 0
		}
		if _, err := f.Write(p[start : start+n]); err != nil {
			f.Close()
			return err
		}
		off += n
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func seqWrite(rng *rand.Rand, path string, size int64) (result, error) {
	p := pattern(rng)
	start := time.Now()
	if err := writeFile(path, p, size); err != nil {
		return result{}, err
	}
	return result{NS: time.Since(start).Nanoseconds(), Bytes: size, Files: 1}, nil
}

func seqRead(rng *rand.Rand, path string, size int64) (result, error) {
	if err := writeFile(path, pattern(rng), size); err != nil {
		return result{}, err
	}
	if err := dropCache(path); err != nil {
		return result{}, err
	}
	buf := make([]byte, blockSize)
	start := time.Now()
	f, err := os.Open(path)
	if err != nil {
		return result{}, err
	}
	var n int64
	for {
		m, err := f.Read(buf)
		n += int64(m)
		if err == io.EOF {
			break
		}
		if err != nil {
			f.Close()
			return result{}, err
		}
	}
	f.Close()
	ns := time.Since(start).Nanoseconds()
	if n != size {
		return result{}, fmt.Errorf("read %d bytes, want %d", n, size)
	}
	return result{NS: ns, Bytes: n, Files: 1}, nil
}

// makeTar makes a tar archive in memory with n files of random sizes and
// data, in folders of filesPerDir files.
func makeTar(rng *rand.Rand, n int) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := make([]byte, maxFileSize)
	mtime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range n {
		dir := fmt.Sprintf("d%03d", i/filesPerDir)
		if i%filesPerDir == 0 {
			_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755, ModTime: mtime})
		}
		size := rng.IntN(maxFileSize)
		for j := range size {
			data[j] = byte(rng.Uint32())
		}
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: fmt.Sprintf("%s/f%03d", dir, i%filesPerDir),
			Mode: 0o644, Size: int64(size), ModTime: mtime})
		_, _ = tw.Write(data[:size])
	}
	_ = tw.Close()
	return buf.Bytes()
}

// untar extracts the archive of makeTar into dst. The names come from
// makeTar, so they are safe.
func untar(archive []byte, dst string) (result, error) {
	var r result
	start := time.Now()
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return result{}, err
		}
		p := filepath.Join(dst, filepath.FromSlash(h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.Mkdir(p, fs.FileMode(h.Mode)); err != nil {
				return result{}, err
			}
		case tar.TypeReg:
			f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fs.FileMode(h.Mode))
			if err != nil {
				return result{}, err
			}
			n, err := io.Copy(f, tr)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return result{}, err
			}
			r.Files++
			r.Bytes += n
		}
	}
	r.NS = time.Since(start).Nanoseconds()
	return r, nil
}

func walk(root string) (result, error) {
	var r result
	start := time.Now()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			r.Files++
			r.Bytes += info.Size()
		}
		return nil
	})
	r.NS = time.Since(start).Nanoseconds()
	return r, err
}

func remove(root string) (result, error) {
	start := time.Now()
	if err := os.RemoveAll(root); err != nil {
		return result{}, err
	}
	return result{NS: time.Since(start).Nanoseconds()}, nil
}

// waiter waits until the guest sees the file name in its folder. It returns
// the text after the name on the output line, and false after waitTimeout.
type waiter interface {
	// prepare gets ready for the file name, before the "wait" line.
	prepare(name string)
	wait(name string) (string, bool)
}

// serve runs stat-server or inotify-server on the folder in args.
func serve(args []string, newWaiter func(dir string) (waiter, error)) error {
	if len(args) != 1 {
		return errors.New("give one folder")
	}
	w, err := newWaiter(args[0])
	if err != nil {
		return err
	}
	in := bufio.NewScanner(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	for in.Scan() {
		name := strings.TrimSpace(in.Text())
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/ ") || len(name) > 255 {
			return fmt.Errorf("bad file name %q", name)
		}
		w.prepare(name)
		fmt.Fprintf(out, "wait %s\n", name)
		if err := out.Flush(); err != nil {
			return err
		}
		what := "timeout"
		extra, ok := w.wait(name)
		if ok {
			what = "seen"
			if extra != "" {
				what = "event"
			}
		}
		line := what + " " + name
		if extra != "" {
			line += " " + extra
		}
		fmt.Fprintln(out, line)
		if err := out.Flush(); err != nil {
			return err
		}
	}
	return in.Err()
}

// statWaiter waits with lstat calls.
type statWaiter struct{ dir string }

func newStatWaiter(dir string) (waiter, error) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	return statWaiter{dir: dir}, nil
}

func (statWaiter) prepare(string) {}

func (w statWaiter) wait(name string) (string, bool) {
	p := filepath.Join(w.dir, name)
	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(p); err == nil {
			return "", true
		}
		time.Sleep(statInterval)
	}
	return "", false
}
