package mirror

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/ghdrope/oci-registry-mirror/internal/config"
)

// WriteAuthFile writes the destination registry credentials to a temporary
// auth file (containers-auth.json format) and returns its path and a
// function that removes it.
//
// skopeo reads the credentials from this file (--authfile) instead of the
// command line (--creds), where any process on the same machine could read
// them with ps. The file is created with mode 0600.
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

	// os.CreateTemp creates the file with mode 0600.
	file, err := os.CreateTemp("", "oci-registry-mirror-auth-*.json")
	if err != nil {
		return "", nil, fmt.Errorf("creating auth file: %w", err)
	}
	path := file.Name()
	cleanup := func() { _ = os.Remove(path) }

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
