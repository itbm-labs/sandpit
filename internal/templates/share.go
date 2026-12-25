package templates

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// The methods in this file give a template to another host: as an image
// archive, or in a registry. The caller checks the image with Scan first.

// archiveManifest is the name of the manifest of a Docker archive.
const archiveManifest = "manifest.json"

// annotationImageName is the annotation of index.json that gives an image
// its full name for containerd (docker load). annotationRefName gives only
// the tag.
const annotationImageName = "io.containerd.image.name"

// pushProgressGap is the time between two progress lines of a push.
const pushProgressGap = time.Second

// Scan looks for the patterns of sc in the manifest, the config and the
// layers of a template. A finding is not an error: it is in the result. An
// image that the scan cannot read completely is an error.
func (s *Store) Scan(ctx context.Context, key string, sc *savelayer.Scanner, progress func(string)) (savelayer.Result, error) {
	is := savelayer.NewImageScanner(sc, 0)
	n := 0
	err := s.ExportBlobs(ctx, key, func(b Blob) error {
		what := "the image config"
		switch n++; {
		case b.Name == exportLayoutFile || b.Name == exportIndexFile:
			return nil
		case n == 3: // after oci-layout and index.json
			what = "the image manifest"
		case n > 4 && progress != nil:
			progress(fmt.Sprintf("checking layer %d for secrets", n-4))
		}
		r, err := b.Open()
		if err != nil {
			return err
		}
		defer r.Close()
		return is.Blob(ctx, what, r)
	})
	return is.Result(), err
}

// WriteArchive writes a template to w as a tar archive that is an OCI image
// layout and also a Docker archive: "docker load", "sandpit template load"
// and the tools for OCI layouts read it. The archive names the image with
// key when key is a tag of a registry reference, else with each tag of the
// template.
func (s *Store) WriteArchive(ctx context.Context, key string, w io.Writer) error {
	t, release, err := s.Acquire(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	tags := archiveNames(key, t.Refs)
	tw := tar.NewWriter(w)
	member := func(name string, size int64, r io.Reader) error {
		// Each archive of the same image is the same.
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := io.Copy(tw, r)
		return err
	}
	var blobs []string
	err = s.ExportBlobs(ctx, t.Digest, func(b Blob) error {
		r, err := b.Open()
		if err != nil {
			return err
		}
		defer r.Close()
		if b.Name != exportIndexFile {
			if b.Name != exportLayoutFile {
				blobs = append(blobs, b.Name)
			}
			return member(b.Name, b.Size, r)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if data, err = nameIndex(data, tags); err != nil {
			return err
		}
		return member(b.Name, int64(len(data)), strings.NewReader(string(data)))
	})
	if err != nil {
		return err
	}
	// The blobs come in the order manifest, config, layers. A layer that is
	// in the image two times comes one time, so the list of the layers
	// comes from the manifest.
	h, err := v1.NewHash(t.Digest)
	if err != nil {
		return err
	}
	mf, err := s.impl.readManifest(h)
	if err != nil {
		return err
	}
	if len(blobs) < 2 {
		return errors.New("the image has no config")
	}
	layers := make([]string, 0, len(mf.Layers))
	for _, l := range mf.Layers {
		layers = append(layers, path.Join(exportBlobDir, l.Digest.Hex))
	}
	doc, err := json.Marshal([]struct {
		Config   string
		RepoTags []string
		Layers   []string
	}{{Config: path.Join(exportBlobDir, mf.Config.Digest.Hex), RepoTags: tags, Layers: layers}})
	if err != nil {
		return err
	}
	if err := member(archiveManifest, int64(len(doc)), strings.NewReader(string(doc))); err != nil {
		return err
	}
	return tw.Close()
}

// archiveNames returns the tags that an archive gives to the image: key
// when it is a tag of a registry reference, else the tags of the template.
func archiveNames(key string, refs []string) []string {
	if src, err := parseSource(key); err == nil && src.kind == kindRegistry {
		for _, r := range refs {
			if r == src.norm {
				refs = []string{r}
				break
			}
		}
	}
	tags := []string{}
	for _, r := range refs {
		src, err := parseSource(r)
		if err != nil || src.kind != kindRegistry || src.digest != "" {
			continue
		}
		tags = append(tags, src.norm)
	}
	return tags
}

// nameIndex gives the one image of index.json its names: one entry for each
// tag, as docker save does.
func nameIndex(data []byte, tags []string) ([]byte, error) {
	var idx v1.IndexManifest
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	if len(idx.Manifests) != 1 || len(tags) == 0 {
		return data, nil
	}
	d := idx.Manifests[0]
	idx.Manifests = nil
	for _, t := range tags {
		ref, err := name.NewTag(t)
		if err != nil {
			return nil, err
		}
		e := d
		e.Annotations = map[string]string{annotationImageName: t, annotationRefName: ref.TagStr()}
		idx.Manifests = append(idx.Manifests, e)
	}
	return json.Marshal(idx)
}

// ParseDestination checks the destination of a push, and returns it in the
// normal form. A destination must be a registry reference with a tag, or
// with no tag, which means "latest".
func ParseDestination(dest string) (string, error) {
	src, err := parseSource(dest)
	switch {
	case err != nil:
		return "", err
	case src.kind != kindRegistry:
		return "", errors.New("the destination must be in a registry")
	case src.digest != "":
		return "", errors.New("the destination must have a tag, not a digest")
	}
	return src.norm, nil
}

// Push copies a template to a registry. The host Docker credential helpers
// give the credentials, as for Pull. dest is a value of ParseDestination.
func (s *Store) Push(ctx context.Context, key, dest string, progress func(string)) error {
	src, err := parseSource(dest)
	if err != nil || src.kind != kindRegistry {
		return fmt.Errorf("invalid destination %q", dest)
	}
	t, release, err := s.Acquire(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	h, err := v1.NewHash(t.Digest)
	if err != nil {
		return err
	}
	img, err := layout.Path(s.impl.layoutPath).Image(h)
	if err != nil {
		return fmt.Errorf("read the template: %w", err)
	}
	opts := s.impl.remoteOptions(ctx)
	if progress != nil {
		ch := make(chan v1.Update, 64)
		stop, done := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			var last time.Time
			for {
				var u v1.Update
				var ok bool
				select {
				case u, ok = <-ch:
				case <-stop: // remote.Write does not close ch after each error
				}
				if !ok {
					return
				}
				if u.Total > 0 && time.Since(last) >= pushProgressGap {
					last = time.Now()
					progress(fmt.Sprintf("pushing %d%% of %d MiB", min(100*u.Complete/u.Total, 100), (u.Total+1<<19)>>20))
				}
			}
		}()
		opts = append(opts, remote.WithProgress(ch))
		defer func() {
			close(stop)
			<-done
		}()
	}
	return remote.Write(src.ref, img, opts...)
}
