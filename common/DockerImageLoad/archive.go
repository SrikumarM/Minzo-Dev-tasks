// SPDX-License-Identifier: Apache-2.0

package main

// The same file is in DockerImageExport and DockerImageLoad: keep both copies the same.

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
)

// maxJSON caps the read of manifest.json and index.json; they are small.
const maxJSON = 8 << 20

// Small blobs are kept while reading, as one may be the manifest of an image without a name: blobs come
// before index.json in the tar. maxBlob caps each, maxBlobs all of them.
const maxBlob, maxBlobs = 64 << 10, 8 << 20

// errBadName is in the error of an archive that names an image with text that is not an image name (or an
// unnamed image with a config that is not a digest): those names would reach the outputs as they are.
var errBadName = errors.New("not an image name")

// digests are the IDs one image of an archive can have on a daemon: its config digest (the image ID of
// the classic store) and its index.json manifest digest (the image ID of the containerd store).
type digests struct{ config, index string }

// is says whether an image ID is one of the digests.
func (d digests) is(id string) bool { return id != "" && (id == d.config || id == d.index) }

// archive is what an image archive (docker save) holds, read without extracting anything.
type archive struct {
	names   map[string]digests // each name, without docker.io/ and library/, and its image
	unnamed []digests          // the images without a name
	entries int                // images in manifest.json
}

// readArchive reads manifest.json (and index.json, when there) of a plain or gzip tar.
func readArchive(p string) (archive, error) {
	a := archive{names: map[string]digests{}}
	f, err := os.Open(p)
	if err != nil {
		return a, fmt.Errorf("it cannot be read: %v", errors.Unwrap(err))
	}
	defer f.Close()
	var rd io.Reader = f // a file, so the tar reader seeks past the layers
	br := bufio.NewReader(f)
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		z, err := gzip.NewReader(br)
		if err != nil {
			return a, fmt.Errorf("it is not a readable gzip file")
		}
		rd = z
	} else if _, err := f.Seek(0, io.SeekStart); err != nil {
		return a, fmt.Errorf("it cannot be read: %v", err)
	}
	var manifest []struct {
		Config   string
		RepoTags []string
	}
	index := map[string]string{} // name -> manifest digest
	var nameless []string        // manifest digests in index.json without a name
	blobs, kept := map[string][]byte{}, 0
	seen := false
	tr := tar.NewReader(rd)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return a, fmt.Errorf("it is not a readable tar archive")
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "/"))
		// Each kept blob counts its name too, so many empty ones cannot fill the memory.
		if hex, ok := strings.CutPrefix(name, "blobs/sha256/"); ok && len(hex) == 64 && h.Size <= maxBlob && kept+int(h.Size)+64 <= maxBlobs {
			if b, err := io.ReadAll(tr); err == nil {
				blobs["sha256:"+hex], kept = b, kept+len(b)+64
			}
		}
		switch name {
		case "manifest.json":
			if err := json.NewDecoder(io.LimitReader(tr, maxJSON)).Decode(&manifest); err != nil {
				return a, fmt.Errorf("its manifest.json cannot be read")
			}
			seen = true
		case "index.json":
			var ix struct {
				Manifests []struct {
					Digest      string
					Annotations map[string]string
				}
			}
			index, nameless = map[string]string{}, nil // the last index.json counts, as the last manifest.json does
			if json.NewDecoder(io.LimitReader(tr, maxJSON)).Decode(&ix) == nil {
				for _, m := range ix.Manifests {
					if n := m.Annotations["io.containerd.image.name"]; n != "" {
						if _, err := imageref.Full("name", n, ""); err != nil {
							return a, fmt.Errorf("its index.json names %q, which is %w", n, errBadName)
						}
						index[imageref.Normal(n)] = m.Digest
					} else {
						nameless = append(nameless, m.Digest)
					}
				}
			}
		}
	}
	if !seen || len(manifest) == 0 {
		return a, fmt.Errorf("it has no manifest.json listing its images")
	}
	// The manifest digest of an image without a name (its ID under the containerd store) is paired with
	// its config digest through the manifest blob.
	byConfig := map[string]string{}
	for _, d := range nameless {
		var m struct{ Config struct{ Digest string } }
		if json.Unmarshal(blobs[d], &m) == nil && m.Config.Digest != "" {
			byConfig[m.Config.Digest] = d
		}
	}
	for _, e := range manifest {
		config := "sha256:" + strings.TrimSuffix(path.Base(e.Config), ".json")
		if len(e.RepoTags) == 0 {
			if !imageref.IsID(config) {
				return a, fmt.Errorf("its manifest.json has an image without a name whose config %q is %w or a sha256 digest", e.Config, errBadName)
			}
			a.unnamed = append(a.unnamed, digests{config: config, index: byConfig[config]})
		}
		for _, t := range e.RepoTags {
			if _, err := imageref.Full("name", t, ""); err != nil {
				return a, fmt.Errorf("its manifest.json names %q, which is %w", t, errBadName)
			}
			a.names[imageref.Normal(t)] = digests{config: config, index: index[imageref.Normal(t)]}
		}
	}
	a.entries = len(manifest)
	return a, nil
}
