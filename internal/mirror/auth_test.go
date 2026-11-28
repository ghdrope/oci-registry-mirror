package mirror

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/ghdrope/oci-registry-mirror/internal/config"
)

// TestWriteAuthFile verifies the file is private, holds the credentials for
// every destination registry in the containers-auth.json format, and is
// removed by the cleanup function.
func TestWriteAuthFile(t *testing.T) {
	images := []config.ImageEntry{
		{Destination: "registry.example.com/team/golang"},
		{Destination: "registry.example.com/team/alpine"},
		{Destination: "localhost:5000/nginx"},
	}

	path, cleanup, err := WriteAuthFile("user", "s3cret", images)
	if err != nil {
		t.Fatalf("WriteAuthFile() error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("auth file not created: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("auth file mode = %o; want 600", mode)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading auth file: %v", err)
	}
	var got struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("auth file is not valid JSON: %v", err)
	}

	wantAuth := base64.StdEncoding.EncodeToString([]byte("user:s3cret"))
	var hosts []string
	for host, entry := range got.Auths {
		hosts = append(hosts, host)
		if entry.Auth != wantAuth {
			t.Errorf("auth for %s = %q; want %q", host, entry.Auth, wantAuth)
		}
	}
	if len(hosts) != 2 || got.Auths["registry.example.com"].Auth == "" || got.Auths["localhost:5000"].Auth == "" {
		t.Errorf("auth file registries = %v; want registry.example.com and localhost:5000", hosts)
	}

	cleanup()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("auth file still exists after cleanup: %v", err)
	}
}

// TestRegistryHost covers references with and without an explicit registry.
func TestRegistryHost(t *testing.T) {
	tests := map[string]string{
		"registry.example.com/team/app":   "registry.example.com",
		"docker://registry.example.com/x": "registry.example.com",
		"localhost:5000/app":              "localhost:5000",
		"localhost/app":                   "localhost",
		"library/alpine":                  "docker.io",
		"alpine":                          "docker.io",
	}
	got := map[string]string{}
	for reference := range tests {
		got[reference] = registryHost(reference)
	}
	if !reflect.DeepEqual(got, tests) {
		t.Errorf("registryHost() = %v; want %v", got, tests)
	}
}
