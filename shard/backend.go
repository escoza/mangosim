// Package shard is the portable sweep runner (W1): it runs a seed range of
// one target, writes one summary line per seed plus the trace and fault
// description of every failing seed, and stamps every record with the guest
// sha and the image digest. Results go through a Backend, so the same runner
// writes to a local directory or to object storage.
//
// What must stay true of this package: SPEC.md in this directory.
package shard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Backend is where a shard writes its results. Keys are slash-separated
// relative paths ("raft/sha256-ab/1-100/summary.jsonl"). Put replaces an
// existing key, so a re-run of a preempted shard is idempotent.
type Backend interface {
	Put(ctx context.Context, key string, data []byte) error
	Get(ctx context.Context, key string) ([]byte, error)
	// List returns the keys under prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
	// DeletePrefix removes every key under prefix (none is not an error).
	DeletePrefix(ctx context.Context, prefix string) error
	// String names the destination for logs.
	String() string
}

// ErrNotFound is returned by Get for a missing key.
var ErrNotFound = errors.New("shard: key not found")

// ErrNoObjectClient is returned by Open for a gs:// URL when no ObjectClient
// is linked in. W1 ships the interface and a stub; the GCS client is W2.
var ErrNoObjectClient = errors.New("shard: object storage client not linked in (cloud backends are not built yet); use a directory")

func checkKey(key string) error {
	if key == "" || strings.HasPrefix(key, "/") || path.Clean(key) != key || key == ".." || strings.HasPrefix(key, "../") {
		return fmt.Errorf("shard: bad key %q", key)
	}
	return nil
}

// DirBackend stores each key as a file under Root.
type DirBackend struct {
	Root string // directory holding the keys as relative paths; must exist or be creatable
}

func (d DirBackend) String() string { return d.Root }

func (d DirBackend) Put(_ context.Context, key string, data []byte) error {
	if err := checkKey(key); err != nil {
		return err
	}
	p := filepath.Join(d.Root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync() // data durable before the rename publishes it
	}
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil { // atomic: a reader never sees half a file
		os.Remove(tmp.Name())
		return err
	}
	if d, err := os.Open(filepath.Dir(p)); err == nil { // make the rename durable too
		d.Sync()
		d.Close()
	}
	return nil
}

func (d DirBackend) DeletePrefix(ctx context.Context, prefix string) error {
	if err := checkKey(strings.TrimSuffix(prefix, "/")); err != nil {
		return err
	}
	keys, err := d.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := os.Remove(filepath.Join(d.Root, filepath.FromSlash(k))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (d DirBackend) Get(_ context.Context, key string) ([]byte, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(d.Root, filepath.FromSlash(key)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return b, err
}

func (d DirBackend) List(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	err := filepath.WalkDir(d.Root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".put-") {
			return nil
		}
		rel, err := filepath.Rel(d.Root, p)
		if err != nil {
			return err
		}
		if k := filepath.ToSlash(rel); strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
		return nil
	})
	sort.Strings(keys)
	return keys, err
}

// ObjectClient is the minimal object-storage API the ObjectBackend needs.
// A GCS (or S3) implementation is W2; tests use MemClient.
type ObjectClient interface {
	PutObject(ctx context.Context, bucket, name string, data []byte) error
	GetObject(ctx context.Context, bucket, name string) ([]byte, error) // wraps ErrNotFound if missing
	ListObjects(ctx context.Context, bucket, prefix string) ([]string, error)
	DeleteObject(ctx context.Context, bucket, name string) error // missing is not an error
}

// ObjectBackend maps keys to objects named <Prefix>/<key> in Bucket.
type ObjectBackend struct {
	Client ObjectClient // object-storage client; never nil
	Bucket string       // bucket holding the objects
	Prefix string       // object name prefix (names are <Prefix>/<key>); "" = bucket root
}

func (o ObjectBackend) String() string {
	return "gs://" + path.Join(o.Bucket, o.Prefix)
}

func (o ObjectBackend) name(key string) string {
	if o.Prefix == "" {
		return key
	}
	return o.Prefix + "/" + key
}

func (o ObjectBackend) Put(ctx context.Context, key string, data []byte) error {
	if err := checkKey(key); err != nil {
		return err
	}
	return o.Client.PutObject(ctx, o.Bucket, o.name(key), data)
}

func (o ObjectBackend) Get(ctx context.Context, key string) ([]byte, error) {
	if err := checkKey(key); err != nil {
		return nil, err
	}
	return o.Client.GetObject(ctx, o.Bucket, o.name(key))
}

func (o ObjectBackend) List(ctx context.Context, prefix string) ([]string, error) {
	names, err := o.Client.ListObjects(ctx, o.Bucket, o.name(prefix))
	if err != nil {
		return nil, err
	}
	strip := ""
	if o.Prefix != "" {
		strip = o.Prefix + "/"
	}
	keys := make([]string, 0, len(names))
	for _, n := range names {
		keys = append(keys, strings.TrimPrefix(n, strip))
	}
	sort.Strings(keys)
	return keys, nil
}

func (o ObjectBackend) DeletePrefix(ctx context.Context, prefix string) error {
	if err := checkKey(strings.TrimSuffix(prefix, "/")); err != nil {
		return err
	}
	names, err := o.Client.ListObjects(ctx, o.Bucket, o.name(prefix))
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := o.Client.DeleteObject(ctx, o.Bucket, n); err != nil {
			return err
		}
	}
	return nil
}

// Open returns the backend for dest: "gs://bucket[/prefix]" is object
// storage through client (ErrNoObjectClient if nil), anything else is a
// local directory (created if missing).
func Open(dest string, client ObjectClient) (Backend, error) {
	if rest, ok := strings.CutPrefix(dest, "gs://"); ok {
		bucket, prefix, _ := strings.Cut(rest, "/")
		if bucket == "" {
			return nil, fmt.Errorf("shard: %q has no bucket", dest)
		}
		if client == nil {
			return nil, ErrNoObjectClient
		}
		return ObjectBackend{Client: client, Bucket: bucket, Prefix: strings.Trim(prefix, "/")}, nil
	}
	if dest == "" {
		return nil, errors.New("shard: empty --out")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	return DirBackend{Root: dest}, nil
}
