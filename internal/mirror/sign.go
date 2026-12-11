package mirror

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Signer holds the Cosign keys used to sign the mirrored images. Each key is
// a Cosign key reference: a file path or env://<VARIABLE> (see CosignKeyRef).
type Signer struct {
	// PrivateKey signs the images. Cosign reads its password from
	// COSIGN_PASSWORD.
	PrivateKey string
	// PublicKey, when set, verifies each signature right after signing.
	PublicKey string
}

// CosignKeyRef returns the Cosign key reference for the environment variable
// name: the file it names, if it holds the path of an existing file (e.g. a
// GitLab "File" CI/CD variable), otherwise env://<name>. It returns "" when
// the variable is unset or empty.
func CosignKeyRef(name string) string {
	value := os.Getenv(name)
	if value == "" {
		return ""
	}
	// The path comes from the operator's own environment, not from user input.
	if info, err := os.Stat(value); err == nil && info.Mode().IsRegular() { //nolint:gosec // G703: trusted path
		return value
	}
	return "env://" + name
}

// signatureTag returns the tag where Cosign 2.x stores the signature of
// digest in the image repository: sha256:<hex> -> sha256-<hex>.sig.
func signatureTag(digest string) string {
	return strings.Replace(digest, ":", "-", 1) + ".sig"
}

// DestinationDigest returns the manifest digest (sha256:...) of image in the
// destination registry, using the credentials in authFile.
func DestinationDigest(ctx context.Context, image, authFile string) (string, error) {
	manifest, err := inspectRaw(ctx, image, "--authfile", authFile)
	if err != nil {
		return "", err
	}
	return manifestDigest(manifest), nil
}

// SignImage signs image (repository@digest) with Cosign and, when the signer
// has a public key, verifies the signature.
//
// Signatures are not uploaded to the public transparency log (Rekor): the
// images live in a private registry. Cosign reads the registry credentials
// from authFile, through DOCKER_CONFIG (see WriteAuthFile).
func SignImage(ctx context.Context, image, authFile string, signer Signer) error {
	sign := execCommand(ctx, "cosign", "sign", "--yes", "--key", signer.PrivateKey, "--tlog-upload=false", image)
	withDockerConfig(sign, authFile)
	sign.Stdout = os.Stdout
	sign.Stderr = os.Stderr
	if err := sign.Run(); err != nil {
		return fmt.Errorf("cosign sign: %w", err)
	}

	if signer.PublicKey == "" {
		return nil
	}
	verify := execCommand(ctx, "cosign", "verify", "--key", signer.PublicKey, "--insecure-ignore-tlog=true", image)
	withDockerConfig(verify, authFile)
	verify.Stdout = io.Discard
	verify.Stderr = os.Stderr
	if err := verify.Run(); err != nil {
		return fmt.Errorf("cosign verify: %w", err)
	}
	return nil
}

// withDockerConfig adds DOCKER_CONFIG=<directory of authFile> to the
// environment of cmd, so Cosign reads the registry credentials from authFile.
func withDockerConfig(cmd *exec.Cmd, authFile string) {
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, "DOCKER_CONFIG="+filepath.Dir(authFile))
}
