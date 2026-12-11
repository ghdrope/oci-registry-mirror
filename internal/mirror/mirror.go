package mirror

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/ghdrope/oci-registry-mirror/internal/config"
	"github.com/ghdrope/oci-registry-mirror/internal/securityscanner"
	"go.uber.org/zap"
	"golang.org/x/mod/semver"
)

// execCommand allows overriding the execution call during unit tests.
var execCommand = exec.CommandContext

// retryTimes is how many times skopeo retries a failed registry request.
const retryTimes = "3"

// notFoundMarkers are the (lowercase) skopeo error messages that mean the
// image or tag is not in the registry. Registries word it differently:
// "manifest unknown" (Docker distribution, GHCR, GitLab, ECR), "name unknown"
// (missing repository) or "not found" (Harbor, Artifactory).
var notFoundMarkers = []string{"manifest unknown", "name unknown", "not found"}

// errNotFound is returned by inspectRaw when the registry reports the image
// as missing.
var errNotFound = errors.New("image not found")

// inspectRaw fetches the raw manifest of image with 'skopeo inspect --raw'.
// --raw only fetches the manifest, so multi-arch images are found even when
// none of their platforms matches the machine running the mirror.
//
// It returns errNotFound when skopeo reports the image as missing. Any other
// failure (wrong credentials, registry unreachable, skopeo not installed,
// ...) is returned as is: treating it as "missing" would hide it.
func inspectRaw(ctx context.Context, image string, extraArgs ...string) ([]byte, error) {
	args := append([]string{"inspect", "--raw", "--retry-times", retryTimes}, extraArgs...)
	cmd := execCommand(ctx, "skopeo", append(args, image)...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return nil, err
	}

	message := strings.TrimSpace(stderr.String())
	lower := strings.ToLower(message)
	for _, marker := range notFoundMarkers {
		if strings.Contains(lower, marker) {
			return nil, errNotFound
		}
	}

	if message == "" {
		return nil, fmt.Errorf("skopeo inspect failed: %w", err)
	}
	return nil, fmt.Errorf("skopeo inspect failed: %w: %s", err, message)
}

// ImageExists reports whether image exists in the destination registry,
// using the credentials in authFile.
func ImageExists(ctx context.Context, image, authFile string) (bool, error) {
	_, err := inspectRaw(ctx, image, "--authfile", authFile)
	if errors.Is(err, errNotFound) {
		return false, nil
	}
	return err == nil, err
}

// SourceDigest returns the manifest digest (sha256:...) that the source tag
// points to right now. Copying and scanning by digest makes sure the image
// that is scanned is the image that is copied, even if the tag moves.
func SourceDigest(ctx context.Context, image string) (string, error) {
	manifest, err := inspectRaw(ctx, image)
	if errors.Is(err, errNotFound) {
		return "", fmt.Errorf("%s not found in the source registry", image)
	}
	if err != nil {
		return "", err
	}
	return manifestDigest(manifest), nil
}

// manifestDigest returns the digest of a raw manifest, as registries compute it.
func manifestDigest(manifest []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(manifest))
}

// CopyImage replicates an OCI image from source public registry to target
// private destination using 'skopeo copy', with the destination credentials
// in authFile.
//
// --all copies every platform of a multi-arch image (and keeps the index),
// instead of only the platform of the machine running the mirror.
func CopyImage(ctx context.Context, source, destination, authFile string) error {
	cmd := execCommand(ctx, "skopeo", "copy", "--all", "--retry-times", retryTimes, "--dest-authfile", authFile, source, destination)

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	return cmd.Run()
}

// The registry and scanner calls used by Run. They are variables so tests
// can replace them.
var (
	imageExists       = ImageExists
	sourceDigest      = SourceDigest
	destinationDigest = DestinationDigest
	copyImage         = CopyImage
	signImage         = SignImage
	scanImage         = securityscanner.CheckVulnerabilities
)

// Options configures Run.
type Options struct {
	// AuthFile holds the destination registry credentials (see WriteAuthFile).
	AuthFile string
	// DryRun checks the source and destination but copies, scans and signs
	// nothing.
	DryRun bool
	// Signer, when set, signs every image at its destination with Cosign.
	Signer *Signer
}

// Summary counts the images handled by Run.
type Summary struct {
	Total    int      // images in the configuration
	Skipped  int      // already present at the destination
	Mirrored int      // copied (or that would be copied, in dry-run mode)
	Signed   int      // signed (or that would be signed, in dry-run mode), with a Signer
	Blocked  []string // not copied: HIGH or CRITICAL vulnerabilities, without ignore-severities
}

// Run mirrors every image to its destination.
//
// For each image that is not already at the destination, Run resolves the
// digest the source tag points to, scans that digest with Trivy, and copies
// that same digest. A vulnerable image without ignore-severities is not
// copied; the other images still are, and Run returns an error at the end.
//
// Each image is copied to its own tag and, when it owns it (see
// latestOwners), to "latest". "latest" is copied first and the explicit tag
// last: the explicit tag marks the image as complete, so an interrupted run
// copies the image again next time. Images tagged "latest" are never
// skipped, since that tag moves and must be refreshed.
//
// With a Signer, each image is signed at its destination once copied. Images
// already at the destination are signed too when they have no signature yet,
// so the images copied before signing was enabled are signed on the next run.
//
// In dry-run mode the source and destination are still inspected (which
// checks the credentials), but nothing is scanned, copied or signed.
func Run(ctx context.Context, logger *zap.Logger, images []config.ImageEntry, opts Options) (Summary, error) {
	var summary Summary
	owners := latestOwners(images)

	for i, entry := range images {
		logger.Info("Processing image",
			zap.String("name", entry.Name),
			zap.String("source", fmt.Sprintf("%s:%s", entry.Source, entry.Tag)),
		)

		summary.Total++

		if err := ctx.Err(); err != nil {
			return summary, fmt.Errorf("mirror execution cancelled: %w", err)
		}

		if entry.Tag != "latest" {
			explicitVersionImage := fmt.Sprintf("docker://%s:%s", entry.Destination, entry.Tag)

			exists, err := imageExists(ctx, explicitVersionImage, opts.AuthFile)
			if err != nil {
				return summary, fmt.Errorf("failed checking image existence for %s: %w", explicitVersionImage, err)
			}

			if exists {
				if err := ensureSigned(ctx, logger, entry.Destination, explicitVersionImage, opts, &summary); err != nil {
					return summary, err
				}
				logger.Info("Explicit version already exists, skipping",
					zap.String("destination", entry.Destination),
					zap.String("tag", entry.Tag),
				)
				summary.Skipped++
				continue
			}
		}

		digest, err := sourceDigest(ctx, fmt.Sprintf("docker://%s:%s", entry.Source, entry.Tag))
		if err != nil {
			return summary, fmt.Errorf("failed resolving digest for %s:%s: %w", entry.Source, entry.Tag, err)
		}
		pinnedSource := fmt.Sprintf("%s@%s", entry.Source, digest)

		if !opts.DryRun {
			vulnerable, err := scanImage(ctx, pinnedSource)
			if err != nil {
				return summary, fmt.Errorf("vulnerability scan failed for %s: %w", pinnedSource, err)
			}
			if vulnerable && !entry.IgnoreSeverities {
				logger.Error("❌ Image has HIGH or CRITICAL vulnerabilities, not copying it", zap.String("source", pinnedSource))
				summary.Blocked = append(summary.Blocked, fmt.Sprintf("%s:%s", entry.Source, entry.Tag))
				continue
			}
			if vulnerable {
				logger.Warn("⚠️ Vulnerabilities found but 'ignore-severities' is set, copying anyway", zap.String("source", pinnedSource))
			}
		}

		sourceImage := "docker://" + pinnedSource

		destinationImage := ""
		for _, destinationTag := range destinationTags(entry.Tag, owners[i]) {
			if err := ctx.Err(); err != nil {
				return summary, fmt.Errorf("mirror execution cancelled: %w", err)
			}

			destinationImage = fmt.Sprintf("docker://%s:%s", entry.Destination, destinationTag)

			if opts.DryRun {
				logger.Info("[DRY-RUN] Image would be mirrored",
					zap.String("from", sourceImage),
					zap.String("to", destinationImage),
				)
				continue
			}

			logger.Info("Mirroring image",
				zap.String("from", sourceImage),
				zap.String("to", destinationImage),
			)

			if err := copyImage(ctx, sourceImage, destinationImage, opts.AuthFile); err != nil {
				return summary, fmt.Errorf("skopeo copy failed for %s:%s: %w", entry.Destination, destinationTag, err)
			}

			logger.Info("Successfully mirrored image",
				zap.String("destination", entry.Destination),
				zap.String("tag", destinationTag),
			)
		}

		if !opts.DryRun {
			if err := ensureSigned(ctx, logger, entry.Destination, destinationImage, opts, &summary); err != nil {
				return summary, err
			}
		}

		summary.Mirrored++
	}

	if len(summary.Blocked) > 0 {
		return summary, fmt.Errorf(
			"🚨 %d images were not copied because they contain HIGH or CRITICAL vulnerabilities: [%s]",
			len(summary.Blocked),
			strings.Join(summary.Blocked, ", "),
		)
	}

	return summary, nil
}

// ensureSigned signs image (docker://repository:tag) with opts.Signer, unless
// its digest is already signed. It does nothing without a Signer.
func ensureSigned(ctx context.Context, logger *zap.Logger, repository, image string, opts Options, summary *Summary) error {
	if opts.Signer == nil {
		return nil
	}

	digest, err := destinationDigest(ctx, image, opts.AuthFile)
	if err != nil {
		return fmt.Errorf("failed resolving digest of %s: %w", image, err)
	}

	signature := fmt.Sprintf("docker://%s:%s", repository, signatureTag(digest))
	signed, err := imageExists(ctx, signature, opts.AuthFile)
	if err != nil {
		return fmt.Errorf("failed checking signature %s: %w", signature, err)
	}
	if signed {
		return nil
	}

	reference := repository + "@" + digest
	summary.Signed++
	if opts.DryRun {
		logger.Info("[DRY-RUN] Image would be signed", zap.String("image", reference))
		return nil
	}

	logger.Info("Signing image", zap.String("image", reference))
	if err := signImage(ctx, reference, opts.AuthFile, *opts.Signer); err != nil {
		return fmt.Errorf("signing %s failed: %w", reference, err)
	}
	return nil
}

// destinationTags returns the tags an image is copied to: "latest" first
// (when the image owns it) and the explicit tag last (see Run).
func destinationTags(tag string, ownsLatest bool) []string {
	if tag == "latest" {
		return []string{"latest"}
	}
	if ownsLatest {
		return []string{"latest", tag}
	}
	return []string{tag}
}

// latestOwners returns, by index in images, the entries whose explicit tag
// should also be copied to "latest" at their destination:
//
//   - a destination with a single entry: that entry;
//   - a destination with an entry tagged "latest": none of the others, since
//     that entry copies "latest" from the source;
//   - a destination with several versions: the highest version, so "latest"
//     doesn't move back when an older version is added. If a tag isn't a
//     version (e.g. "bookworm"), there is no clear highest, so "latest" is
//     left alone.
func latestOwners(images []config.ImageEntry) map[int]bool {
	byDestination := map[string][]int{}
	for i, entry := range images {
		byDestination[entry.Destination] = append(byDestination[entry.Destination], i)
	}

	owners := map[int]bool{}
	for _, indexes := range byDestination {
		if len(indexes) == 1 {
			owners[indexes[0]] = true
			continue
		}

		highest := -1
		for _, i := range indexes {
			version := "v" + strings.TrimPrefix(images[i].Tag, "v")
			if images[i].Tag == "latest" || !semver.IsValid(version) {
				highest = -1
				break
			}
			if highest == -1 || semver.Compare(version, "v"+strings.TrimPrefix(images[highest].Tag, "v")) > 0 {
				highest = i
			}
		}
		if highest != -1 {
			owners[highest] = true
		}
	}
	return owners
}
