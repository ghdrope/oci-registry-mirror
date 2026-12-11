package mirror

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ghdrope/oci-registry-mirror/internal/config"
	"go.uber.org/zap"
)

// fakeSkopeo makes execCommand run TestHelperProcess instead of skopeo, which
// writes stdout and stderr and exits with exitCode. The skopeo arguments are
// stored in *gotArgs. exitCode "OS_ERR" simulates a binary that can't be
// started.
func fakeSkopeo(t *testing.T, exitCode, stdout, stderr string, gotArgs *[]string) {
	t.Helper()
	oldExec := execCommand
	t.Cleanup(func() { execCommand = oldExec })

	execCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name != "skopeo" {
			t.Fatalf("unexpected binary %q; want skopeo", name)
		}
		if gotArgs != nil {
			*gotArgs = args
		}

		// A missing binary makes cmd.Run() fail during Start() with a system
		// error instead of an ExitError.
		if exitCode == "OS_ERR" {
			return exec.CommandContext(ctx, "/nonexistent/binary/path/to/force/error")
		}

		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHelperProcess", "--")
		cmd.Env = append(os.Environ(),
			"WANT_HELPER_PROCESS=1",
			"SIMULATED_EXIT_CODE="+exitCode,
			"SIMULATED_STDOUT="+stdout,
			"SIMULATED_STDERR="+stderr,
		)
		return cmd
	}
}

// TestImageExists verifies the behavior of ImageExists depending on Skopeo
// returns, and that the credentials are passed as a file, never inline.
func TestImageExists(t *testing.T) {
	tests := []struct {
		name         string
		exitCode     string
		stderr       string
		expectExists bool
		expectError  string
	}{
		{
			name:         "image exists in target registry",
			exitCode:     "0",
			expectExists: true,
		},
		{
			name:     "missing tag (manifest unknown)",
			exitCode: "1",
			stderr:   `time="..." level=fatal msg="Error parsing image name: reading manifest 99.99 in harbor/ubuntu: manifest unknown"`,
		},
		{
			name:     "missing repository (name unknown)",
			exitCode: "1",
			stderr:   "reading manifest 1.0 in registry/missing: name unknown: repository name not known to registry",
		},
		{
			name:     "missing artifact (Harbor not found)",
			exitCode: "1",
			stderr:   "reading manifest 1.0 in harbor/project/x: unknown: artifact project/x:1.0 not found",
		},
		{
			name:        "wrong credentials are an error, not a missing image",
			exitCode:    "1",
			stderr:      "reading manifest 22.04 in harbor/ubuntu: unauthorized: authentication required",
			expectError: "unauthorized: authentication required",
		},
		{
			name:        "failure without stderr",
			exitCode:    "1",
			expectError: "skopeo inspect failed: exit status 1",
		},
		{
			name:        "critical os error occurred (skopeo execution blocks)",
			exitCode:    "OS_ERR",
			expectError: "no such file or directory",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var args []string
			fakeSkopeo(t, tt.exitCode, "", tt.stderr, &args)

			exists, err := ImageExists(context.Background(), "docker://harbor/ubuntu:22.04", "/tmp/auth.json")

			if tt.expectError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.expectError) {
					t.Fatalf("ImageExists() error = %v; want containing %q", err, tt.expectError)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if exists != tt.expectExists {
				t.Errorf("unexpected exists outcome: got %v, want %v", exists, tt.expectExists)
			}

			want := []string{"inspect", "--raw", "--retry-times", retryTimes, "--authfile", "/tmp/auth.json", "docker://harbor/ubuntu:22.04"}
			if !reflect.DeepEqual(args, want) {
				t.Errorf("skopeo args = %v; want %v", args, want)
			}
		})
	}
}

// TestSourceDigest verifies the digest is the sha256 of the raw manifest,
// which is how registries compute it.
func TestSourceDigest(t *testing.T) {
	t.Run("digest of the manifest", func(t *testing.T) {
		manifest := `{"schemaVersion":2}`
		var args []string
		fakeSkopeo(t, "0", manifest, "", &args)

		got, err := SourceDigest(context.Background(), "docker://docker.io/library/golang:1.27")
		if err != nil {
			t.Fatalf("SourceDigest() error: %v", err)
		}
		// The helper process writes stdout with a trailing newline.
		if want := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(manifest+"\n"))); got != want {
			t.Errorf("SourceDigest() = %q; want %q", got, want)
		}
		want := []string{"inspect", "--raw", "--retry-times", retryTimes, "docker://docker.io/library/golang:1.27"}
		if !reflect.DeepEqual(args, want) {
			t.Errorf("skopeo args = %v; want %v (no destination credentials)", args, want)
		}
	})

	t.Run("missing source tag", func(t *testing.T) {
		fakeSkopeo(t, "1", "", "manifest unknown", nil)

		_, err := SourceDigest(context.Background(), "docker://docker.io/library/golang:0.0")
		if err == nil || !strings.Contains(err.Error(), "not found in the source registry") {
			t.Fatalf("SourceDigest() error = %v; want a not found error", err)
		}
	})
}

// TestCopyImage verifies the wrapper handling of Skopeo copies, that every
// platform of multi-arch images is copied, and that the credentials are
// passed as a file.
func TestCopyImage(t *testing.T) {
	tests := []struct {
		name        string
		exitCode    string
		expectError bool
	}{
		{name: "successful copy run", exitCode: "0"},
		{name: "failed copy run", exitCode: "1", expectError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var args []string
			fakeSkopeo(t, tt.exitCode, "", "", &args)

			err := CopyImage(context.Background(), "docker://src@sha256:abc", "docker://dst:tag", "/tmp/auth.json")

			if (err != nil) != tt.expectError {
				t.Fatalf("CopyImage() error = %v; want error %v", err, tt.expectError)
			}

			want := []string{"copy", "--all", "--retry-times", retryTimes, "--dest-authfile", "/tmp/auth.json", "docker://src@sha256:abc", "docker://dst:tag"}
			if !reflect.DeepEqual(args, want) {
				t.Errorf("skopeo args = %v; want %v", args, want)
			}
		})
	}
}

// fakeRegistry replaces the registry and scanner calls used by Run.
// existing lists the destination references already present; vulnerable
// the pinned sources Trivy flags. copies records every copy as
// "source -> destination", scanned every scanned reference.
type fakeRegistry struct {
	existing   map[string]bool
	vulnerable map[string]bool
	inspectErr error
	digestErr  error
	scanErr    error
	copyErr    error
	signErr    error
	copies     []string
	signed     []string
	inspected  []string
	scanned    []string
}

const authFile = "/tmp/auth.json"

func (f *fakeRegistry) install(t *testing.T) {
	t.Helper()
	oldExists, oldDigest, oldCopy, oldScan := imageExists, sourceDigest, copyImage, scanImage
	oldDestinationDigest, oldSign := destinationDigest, signImage
	t.Cleanup(func() {
		imageExists, sourceDigest, copyImage, scanImage = oldExists, oldDigest, oldCopy, oldScan
		destinationDigest, signImage = oldDestinationDigest, oldSign
	})

	imageExists = func(_ context.Context, image, auth string) (bool, error) {
		if auth != authFile {
			t.Errorf("imageExists auth file = %q; want %q", auth, authFile)
		}
		f.inspected = append(f.inspected, image)
		return f.existing[image], f.inspectErr
	}
	// Every source resolves to "sha256:<tag>", so tests can tell them apart.
	sourceDigest = func(_ context.Context, image string) (string, error) {
		_, tag, _ := strings.Cut(strings.TrimPrefix(image, "docker://docker.io/library/"), ":")
		return "sha256:" + tag, f.digestErr
	}
	scanImage = func(_ context.Context, image string) (bool, error) {
		f.scanned = append(f.scanned, image)
		return f.vulnerable[image], f.scanErr
	}
	copyImage = func(_ context.Context, source, destination, auth string) error {
		if auth != authFile {
			t.Errorf("copyImage auth file = %q; want %q", auth, authFile)
		}
		f.copies = append(f.copies, source+" -> "+destination)
		return f.copyErr
	}
	// Every destination resolves to "sha256:<tag>" too.
	destinationDigest = func(_ context.Context, image, _ string) (string, error) {
		_, tag, _ := strings.Cut(strings.TrimPrefix(image, "docker://registry/"), ":")
		return "sha256:" + tag, nil
	}
	signImage = func(_ context.Context, image, auth string, signer Signer) error {
		if auth != authFile || signer.PrivateKey != "env://KEY" {
			t.Errorf("signImage auth file = %q, signer = %+v", auth, signer)
		}
		f.signed = append(f.signed, image)
		return f.signErr
	}
}

var (
	golang = config.ImageEntry{Name: "golang", Source: "docker.io/library/golang", Destination: "registry/golang", Tag: "1.27"}
	alpine = config.ImageEntry{Name: "alpine", Source: "docker.io/library/alpine", Destination: "registry/alpine", Tag: "3.22"}
)

func run(ctx context.Context, images []config.ImageEntry, dryRun bool) (Summary, error) {
	return Run(ctx, zap.NewNop(), images, Options{AuthFile: authFile, DryRun: dryRun})
}

// TestRunMirrorsMissingImages verifies missing images are scanned and copied
// by digest, to "latest" first and to their own tag last, and present images
// are skipped without being scanned.
func TestRunMirrorsMissingImages(t *testing.T) {
	reg := &fakeRegistry{existing: map[string]bool{"docker://registry/alpine:3.22": true}}
	reg.install(t)

	summary, err := run(context.Background(), []config.ImageEntry{golang, alpine}, false)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	wantCopies := []string{
		"docker://docker.io/library/golang@sha256:1.27 -> docker://registry/golang:latest",
		"docker://docker.io/library/golang@sha256:1.27 -> docker://registry/golang:1.27",
	}
	if !reflect.DeepEqual(reg.copies, wantCopies) {
		t.Errorf("copies = %v; want %v", reg.copies, wantCopies)
	}
	if want := []string{"docker.io/library/golang@sha256:1.27"}; !reflect.DeepEqual(reg.scanned, want) {
		t.Errorf("scanned = %v; want %v (the pinned digest, skipped images not scanned)", reg.scanned, want)
	}
	if want := (Summary{Total: 2, Skipped: 1, Mirrored: 1}); !reflect.DeepEqual(summary, want) {
		t.Errorf("summary = %+v; want %+v", summary, want)
	}
}

// TestRunBlocksVulnerableImages verifies a vulnerable image is not copied,
// the other images still are, and the run fails at the end. With
// ignore-severities the image is copied anyway.
func TestRunBlocksVulnerableImages(t *testing.T) {
	reg := &fakeRegistry{vulnerable: map[string]bool{
		"docker.io/library/golang@sha256:1.27": true,
		"docker.io/library/alpine@sha256:3.22": true,
	}}
	reg.install(t)
	ignored := alpine
	ignored.IgnoreSeverities = true

	summary, err := run(context.Background(), []config.ImageEntry{golang, ignored}, false)
	if err == nil || !strings.Contains(err.Error(), "docker.io/library/golang:1.27") {
		t.Fatalf("Run() error = %v; want the blocked image listed", err)
	}

	wantCopies := []string{
		"docker://docker.io/library/alpine@sha256:3.22 -> docker://registry/alpine:latest",
		"docker://docker.io/library/alpine@sha256:3.22 -> docker://registry/alpine:3.22",
	}
	if !reflect.DeepEqual(reg.copies, wantCopies) {
		t.Errorf("copies = %v; want %v", reg.copies, wantCopies)
	}
	if want := []string{"docker.io/library/golang:1.27"}; !reflect.DeepEqual(summary.Blocked, want) {
		t.Errorf("blocked = %v; want %v", summary.Blocked, want)
	}
	if summary.Mirrored != 1 {
		t.Errorf("summary = %+v; want 1 mirrored", summary)
	}
}

// TestRunLatestTagIsAlwaysRefreshed verifies an image tagged "latest" is
// copied on every run (once, to "latest"), since that tag moves.
func TestRunLatestTagIsAlwaysRefreshed(t *testing.T) {
	reg := &fakeRegistry{existing: map[string]bool{"docker://registry/nginx:latest": true}}
	reg.install(t)
	nginx := config.ImageEntry{Name: "nginx", Source: "docker.io/library/nginx", Destination: "registry/nginx", Tag: "latest"}

	summary, err := run(context.Background(), []config.ImageEntry{nginx}, false)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	if len(reg.inspected) != 0 {
		t.Errorf("inspected = %v; an image tagged latest must not be skipped", reg.inspected)
	}
	want := []string{"docker://docker.io/library/nginx@sha256:latest -> docker://registry/nginx:latest"}
	if !reflect.DeepEqual(reg.copies, want) {
		t.Errorf("copies = %v; want %v", reg.copies, want)
	}
	if summary.Mirrored != 1 || summary.Skipped != 0 {
		t.Errorf("summary = %+v; want 1 mirrored, 0 skipped", summary)
	}
}

// TestRunLatestFollowsHighestVersion verifies that with several versions of
// the same image, only the highest moves "latest", whatever the order.
func TestRunLatestFollowsHighestVersion(t *testing.T) {
	reg := &fakeRegistry{}
	reg.install(t)
	newer := golang
	newer.Tag = "1.28"

	if _, err := run(context.Background(), []config.ImageEntry{newer, golang}, false); err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	want := []string{
		"docker://docker.io/library/golang@sha256:1.28 -> docker://registry/golang:latest",
		"docker://docker.io/library/golang@sha256:1.28 -> docker://registry/golang:1.28",
		"docker://docker.io/library/golang@sha256:1.27 -> docker://registry/golang:1.27",
	}
	if !reflect.DeepEqual(reg.copies, want) {
		t.Errorf("copies = %v; want %v", reg.copies, want)
	}
}

// TestLatestOwners covers the rules deciding which entry moves "latest".
func TestLatestOwners(t *testing.T) {
	entry := func(destination, tag string) config.ImageEntry {
		return config.ImageEntry{Destination: destination, Tag: tag}
	}
	tests := []struct {
		name   string
		images []config.ImageEntry
		want   map[int]bool
	}{
		{
			name:   "single entry per destination",
			images: []config.ImageEntry{entry("r/a", "bookworm"), entry("r/b", "3.22")},
			want:   map[int]bool{0: true, 1: true},
		},
		{
			name:   "highest version wins",
			images: []config.ImageEntry{entry("r/a", "1.9.2"), entry("r/a", "1.10.0"), entry("r/a", "v1.2")},
			want:   map[int]bool{1: true},
		},
		{
			name:   "non-version tag leaves latest alone",
			images: []config.ImageEntry{entry("r/a", "1.27"), entry("r/a", "bookworm")},
			want:   map[int]bool{},
		},
		{
			name:   "an entry tagged latest owns it",
			images: []config.ImageEntry{entry("r/a", "1.27"), entry("r/a", "latest")},
			want:   map[int]bool{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := latestOwners(tt.images); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("latestOwners() = %v; want %v", got, tt.want)
			}
		})
	}
}

// TestRunSignsImages verifies, with a Signer, that copied images are signed
// by digest, that images already present are signed when they have no
// signature yet, and that signed images are not signed again.
func TestRunSignsImages(t *testing.T) {
	debian := config.ImageEntry{Name: "debian", Source: "docker.io/library/debian", Destination: "registry/debian", Tag: "bookworm"}
	reg := &fakeRegistry{existing: map[string]bool{
		"docker://registry/alpine:3.22":                true,
		"docker://registry/debian:bookworm":            true,
		"docker://registry/debian:sha256-bookworm.sig": true,
	}}
	reg.install(t)
	signer := &Signer{PrivateKey: "env://KEY"}

	summary, err := Run(context.Background(), zap.NewNop(), []config.ImageEntry{golang, alpine, debian}, Options{AuthFile: authFile, Signer: signer})
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	if want := []string{"registry/golang@sha256:1.27", "registry/alpine@sha256:3.22"}; !reflect.DeepEqual(reg.signed, want) {
		t.Errorf("signed = %v; want %v", reg.signed, want)
	}
	if want := (Summary{Total: 3, Skipped: 2, Mirrored: 1, Signed: 2}); !reflect.DeepEqual(summary, want) {
		t.Errorf("summary = %+v; want %+v", summary, want)
	}

	t.Run("dry-run signs nothing", func(t *testing.T) {
		reg.signed = nil
		summary, err := Run(context.Background(), zap.NewNop(), []config.ImageEntry{alpine}, Options{AuthFile: authFile, Signer: signer, DryRun: true})
		if err != nil {
			t.Fatalf("Run() error: %v", err)
		}
		if len(reg.signed) != 0 || summary.Signed != 1 {
			t.Errorf("signed = %v, summary = %+v; want nothing signed, 1 counted", reg.signed, summary)
		}
	})

	t.Run("signing failure stops the run", func(t *testing.T) {
		reg.signErr = errors.New("bad password")
		_, err := Run(context.Background(), zap.NewNop(), []config.ImageEntry{alpine}, Options{AuthFile: authFile, Signer: signer})
		if err == nil || !strings.Contains(err.Error(), "signing registry/alpine@sha256:3.22 failed") {
			t.Fatalf("Run() error = %v; want a signing error", err)
		}
	})
}

// TestRunDryRun verifies dry-run still inspects the source and destination
// (which checks the credentials) but scans and copies nothing.
func TestRunDryRun(t *testing.T) {
	reg := &fakeRegistry{}
	reg.install(t)

	summary, err := run(context.Background(), []config.ImageEntry{golang}, true)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	if len(reg.copies)+len(reg.scanned) != 0 {
		t.Errorf("dry-run copied %v, scanned %v", reg.copies, reg.scanned)
	}
	if !slices.Equal(reg.inspected, []string{"docker://registry/golang:1.27"}) {
		t.Errorf("inspected = %v; want the explicit destination tag", reg.inspected)
	}
	if want := (Summary{Total: 1, Mirrored: 1}); !reflect.DeepEqual(summary, want) {
		t.Errorf("summary = %+v; want %+v", summary, want)
	}
}

// TestRunErrors verifies registry and scanner failures stop the run, and
// that a failed copy never reaches the explicit tag (so the next run
// retries it).
func TestRunErrors(t *testing.T) {
	tests := []struct {
		name    string
		reg     *fakeRegistry
		wantErr string
	}{
		{"inspect failure", &fakeRegistry{inspectErr: errors.New("unauthorized")}, "failed checking image existence"},
		{"digest failure", &fakeRegistry{digestErr: errors.New("unreachable")}, "failed resolving digest"},
		{"scan failure", &fakeRegistry{scanErr: errors.New("trivy crashed")}, "vulnerability scan failed"},
		{"copy failure", &fakeRegistry{copyErr: errors.New("boom")}, "skopeo copy failed for registry/golang:latest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.reg.install(t)

			summary, err := run(context.Background(), []config.ImageEntry{golang, alpine}, false)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Run() error = %v; want containing %q", err, tt.wantErr)
			}
			if len(tt.reg.copies) > 1 {
				t.Errorf("copies = %v; want the run to stop at the first failure", tt.reg.copies)
			}
			if summary.Mirrored != 0 {
				t.Errorf("summary = %+v; want nothing mirrored", summary)
			}
		})
	}
}

// TestRunCancelled verifies a cancelled context stops the run before any
// registry call.
func TestRunCancelled(t *testing.T) {
	reg := &fakeRegistry{}
	reg.install(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := run(ctx, []config.ImageEntry{golang}, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v; want context.Canceled", err)
	}
	if len(reg.inspected)+len(reg.copies) != 0 {
		t.Errorf("registry was called after cancellation: %v %v", reg.inspected, reg.copies)
	}
}

// TestRunCancelledBetweenCopies verifies the run stops between the copies of
// an image when the context is cancelled.
func TestRunCancelledBetweenCopies(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reg := &fakeRegistry{}
	reg.install(t)
	copyImage = func(_ context.Context, source, destination, _ string) error {
		reg.copies = append(reg.copies, source+" -> "+destination)
		cancel()
		return nil
	}

	_, err := run(ctx, []config.ImageEntry{golang}, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v; want context.Canceled", err)
	}
	if len(reg.copies) != 1 {
		t.Errorf("copies = %v; want only the first copy", reg.copies)
	}
}

// TestHelperProcess is not a real test. It is used to simulate Skopeo command
// execution returns inside tests hermetically.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("WANT_HELPER_PROCESS") != "1" {
		return
	}

	if stdout := os.Getenv("SIMULATED_STDOUT"); stdout != "" {
		_, _ = fmt.Fprintln(os.Stdout, stdout)
	}
	if stderr := os.Getenv("SIMULATED_STDERR"); stderr != "" {
		_, _ = fmt.Fprintln(os.Stderr, stderr)
	}

	if os.Getenv("SIMULATED_EXIT_CODE") == "1" {
		os.Exit(1)
	}

	os.Exit(0)
}
