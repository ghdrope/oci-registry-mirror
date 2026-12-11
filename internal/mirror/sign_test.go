package mirror

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ghdrope/oci-registry-mirror/internal/testhelper"
)

// fakeCommands makes execCommand run TestHelperProcess and records each call
// as "<binary> <args...>". The calls listed in fail exit with status 1.
func fakeCommands(t *testing.T, fail map[string]bool, calls *[]string) {
	t.Helper()
	oldExec := execCommand
	t.Cleanup(func() { execCommand = oldExec })

	execCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		call := strings.Join(append([]string{name}, args...), " ")
		*calls = append(*calls, call)

		exitCode := "0"
		if fail[name+" "+args[0]] {
			exitCode = "1"
		}
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperProcess", "--")
		cmd.Env = append(os.Environ(), "WANT_HELPER_PROCESS=1", "SIMULATED_EXIT_CODE="+exitCode)
		return cmd
	}
}

// TestSignImage verifies the Cosign calls: sign without the transparency
// log, then verify when there is a public key, with the registry
// credentials read from the auth file directory.
func TestSignImage(t *testing.T) {
	const image = "registry/golang@sha256:abc"
	auth := filepath.Join(t.TempDir(), "config.json")

	tests := []struct {
		name      string
		signer    Signer
		fail      map[string]bool
		wantCalls []string
		wantErr   string
	}{
		{
			name:      "sign only",
			signer:    Signer{PrivateKey: "env://KEY"},
			wantCalls: []string{"cosign sign --yes --key env://KEY --tlog-upload=false " + image},
		},
		{
			name:   "sign and verify",
			signer: Signer{PrivateKey: "env://KEY", PublicKey: "/keys/cosign.pub"},
			wantCalls: []string{
				"cosign sign --yes --key env://KEY --tlog-upload=false " + image,
				"cosign verify --key /keys/cosign.pub --insecure-ignore-tlog=true " + image,
			},
		},
		{
			name:      "sign failure",
			signer:    Signer{PrivateKey: "env://KEY", PublicKey: "/keys/cosign.pub"},
			fail:      map[string]bool{"cosign sign": true},
			wantCalls: []string{"cosign sign --yes --key env://KEY --tlog-upload=false " + image},
			wantErr:   "cosign sign",
		},
		{
			name:   "verify failure",
			signer: Signer{PrivateKey: "env://KEY", PublicKey: "/keys/cosign.pub"},
			fail:   map[string]bool{"cosign verify": true},
			wantCalls: []string{
				"cosign sign --yes --key env://KEY --tlog-upload=false " + image,
				"cosign verify --key /keys/cosign.pub --insecure-ignore-tlog=true " + image,
			},
			wantErr: "cosign verify",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			fakeCommands(t, tt.fail, &calls)

			err := SignImage(context.Background(), image, auth, tt.signer)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("SignImage() error: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("SignImage() error = %v; want containing %q", err, tt.wantErr)
			}
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("calls = %v; want %v", calls, tt.wantCalls)
			}
		})
	}
}

// TestSignImageDockerConfig verifies Cosign reads the credentials from the
// directory of the auth file.
func TestSignImageDockerConfig(t *testing.T) {
	oldExec := execCommand
	t.Cleanup(func() { execCommand = oldExec })

	var got *exec.Cmd
	execCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		got = exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperProcess", "--")
		return got
	}

	dir := t.TempDir()
	if err := SignImage(context.Background(), "r/x@sha256:abc", filepath.Join(dir, "config.json"), Signer{PrivateKey: "env://KEY"}); err != nil {
		t.Fatalf("SignImage() error: %v", err)
	}
	if !slices.Contains(got.Env, "DOCKER_CONFIG="+dir) {
		t.Errorf("cosign environment has no DOCKER_CONFIG=%s", dir)
	}
}

// TestCosignKeyRef covers keys given inline, as a file, and unset.
func TestCosignKeyRef(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cosign.key")
	if err := os.WriteFile(file, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct{ name, value, want string }{
		{"inline key", "-----BEGIN ENCRYPTED SIGSTORE PRIVATE KEY-----", "env://TEST_COSIGN_KEY"},
		{"file variable", file, file},
		{"unset", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer testhelper.SetEnv("TEST_COSIGN_KEY", tt.value)()
			if got := CosignKeyRef("TEST_COSIGN_KEY"); got != tt.want {
				t.Errorf("CosignKeyRef() = %q; want %q", got, tt.want)
			}
		})
	}
}

// TestSignatureTag verifies the Cosign 2.x signature tag.
func TestSignatureTag(t *testing.T) {
	if got := signatureTag("sha256:abc"); got != "sha256-abc.sig" {
		t.Errorf("signatureTag() = %q; want sha256-abc.sig", got)
	}
}

// TestDestinationDigest verifies the destination is inspected with the
// credentials, and errors are returned.
func TestDestinationDigest(t *testing.T) {
	var args []string
	fakeSkopeo(t, "0", `{"schemaVersion":2}`, "", &args)

	if _, err := DestinationDigest(context.Background(), "docker://registry/golang:1.27", "/tmp/auth.json"); err != nil {
		t.Fatalf("DestinationDigest() error: %v", err)
	}
	want := []string{"inspect", "--raw", "--retry-times", retryTimes, "--authfile", "/tmp/auth.json", "docker://registry/golang:1.27"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("skopeo args = %v; want %v", args, want)
	}

	fakeSkopeo(t, "1", "", "unauthorized", nil)
	if _, err := DestinationDigest(context.Background(), "docker://registry/golang:1.27", "/tmp/auth.json"); err == nil {
		t.Error("DestinationDigest() error = nil; want an error")
	}
}
