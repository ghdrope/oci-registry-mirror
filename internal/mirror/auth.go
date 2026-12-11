package mirror

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ghdrope/oci-registry-mirror/internal/config"
)

// WriteAuthFile writes the destination registry credentials to a temporary
// auth file (containers-auth.json format) and returns its path and a
// function that removes it.
//
// skopeo reads the credentials from this file (--authfile) instead of the
// command line (--creds), where any process on the same machine could read
// them with ps. The file is named config.json, in a private temporary
// directory, so Cosign can read it too (DOCKER_CONFIG=<directory>). The
// directory is created with mode 0700 and the file with mode 0600.
//
// The same credentials are written for every destination registry in images.
func WriteAuthFile(username, password string, images []config.ImageEntry) (string, func(), error) {
	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))

	type entry struct {
		Auth string `json:"auth"`
	}
	auths := map[string]entry{}
	for _, image := range images {
		auths[registryHost(image.Destination)] = entry{Auth: auth}
	}

	data, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		return "", nil, fmt.Errorf("encoding auth file: %w", err)
	}

	// os.MkdirTemp creates the directory with mode 0700.
	dir, err := os.MkdirTemp("", "oci-registry-mirror-auth-")
	if err != nil {
		return "", nil, fmt.Errorf("creating auth directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	path := filepath.Join(dir, "config.json")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("creating auth file: %w", err)
	}

	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		cleanup()
		return "", nil, fmt.Errorf("writing auth file: %w", err)
	}
	if err := file.Close(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("writing auth file: %w", err)
	}

	return path, cleanup, nil
}

// registryHost returns the registry part of an image reference, e.g.
// "registry.example.com:5000" for "registry.example.com:5000/team/app".
// References without a registry (e.g. "library/alpine") belong to Docker Hub.
func registryHost(reference string) string {
	reference = strings.TrimPrefix(reference, "docker://")
	host, _, found := strings.Cut(reference, "/")
	if !found || (!strings.ContainsAny(host, ".:") && host != "localhost") {
		return "docker.io"
	}
	return host
}
