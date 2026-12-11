# oci-registry-mirror

A CLI that mirrors the container images your infrastructure depends on from public registries into your private registry, scans them for vulnerabilities on the way and, optionally, signs them with [Cosign](https://github.com/sigstore/cosign).

Pulling straight from Docker Hub means rate limits and images nobody has checked. This tool keeps a list of the images you use in one file, scans them with [Trivy](https://github.com/aquasecurity/trivy), and copies them with [skopeo](https://github.com/containers/skopeo), so vulnerable images never reach your registry.

## Requirements

`skopeo` and `trivy` in the `PATH` (and `cosign` 2.x to sign the images), or use the container image, which includes all three:

```bash
docker pull ghcr.io/ghdrope/oci-registry-mirror:latest
```

The destination registry credentials are read from the environment:

- `REGISTRY_USERNAME`
- `REGISTRY_PASSWORD`

They are passed to skopeo through a temporary auth file (mode `0600`, removed at the end), never on the command line, where other processes on the machine could read them.

## Configuration

The images are listed in `images.yaml`:

```yaml
images:
  - name: golang
    source: docker.io/library/golang
    destination: registry.example.com/docker-hub/golang
    tag: "1.27.4"
    ignore-severities: true # Optional: report vulnerabilities without failing
```

## Usage

```bash
oci-registry-mirror scan              # scan every source image
oci-registry-mirror mirror --dry-run  # show what would be copied
oci-registry-mirror mirror            # scan and copy the missing images
```

Use `--config` to read a different file (default: `images.yaml`).

### scan

Scans each source image for HIGH and CRITICAL vulnerabilities, without copying anything. All images are scanned before deciding, so the summary lists every failing image at once. The command fails if any vulnerable image doesn't have `ignore-severities: true`. Useful to check a change to `images.yaml` before it is merged.

### mirror

For each image missing at the destination:

1. Resolves the digest the source tag points to.
2. Scans that digest. A vulnerable image without `ignore-severities: true` is not copied; the other images still are, and the run fails at the end.
3. Copies that same digest, with all its platforms (multi-arch), to its own tag and to `latest`.

Copying by digest means the image that was scanned is the image that is copied, even if the tag moves at the source in between.

- An image whose tag already exists at the destination is skipped, so runs are cheap to repeat.
- Images with `tag: latest` are copied on every run, since that tag moves.
- With signing enabled, each image is signed once copied (see [Signing](#signing)).
- With several versions of the same image, `latest` points to the highest one, so adding an older version doesn't move it back. If a tag isn't a version (e.g. `bookworm`), `latest` is left alone for that image.
- With `--dry-run` nothing is scanned or copied, but the source and destination are still checked, so wrong credentials fail the run.

## Signing

Set `COSIGN_PRIVATE_KEY` to sign every mirrored image with Cosign at its destination:

| Variable | |
|---|---|
| `COSIGN_PRIVATE_KEY` | The private key (its content, or the path of a file holding it). Enables signing. |
| `COSIGN_PASSWORD` | The password of the private key. |
| `COSIGN_PUBLIC_KEY` | Optional: the public key (content or path), to verify each signature right after signing. |

Generate a key pair with `cosign generate-key-pair`.

- The image is signed by digest, so the signature covers all its tags. For a multi-arch image, the index is signed.
- Images already at the destination are signed too when they have no signature yet, so enabling signing also signs the images mirrored before.
- A signed image is not signed again.
- Signatures are not uploaded to the public transparency log (Rekor), since the images live in a private registry. Verify them with:

  ```bash
  cosign verify --key cosign.pub --insecure-ignore-tlog=true registry.example.com/docker-hub/golang:1.27.4
  ```

- The container image ships Cosign 2.x, which stores signatures as tags (`sha256-<digest>.sig`) in the image repository, so it works with registries that don't implement the OCI 1.1 referrers API (e.g. Harbor before 2.8).
- With `--dry-run`, the images that would be signed are listed, but nothing is signed.

## Keeping images up to date with Renovate

[Renovate](https://docs.renovatebot.com) can open a pull request whenever a new tag is released for an image in `images.yaml`. Add this custom manager to your `renovate.json`:

```json
{
  "customManagers": [
    {
      "customType": "regex",
      "managerFilePatterns": ["/^images\\.yaml$/"],
      "matchStrings": [
        "- name:\\s*[^\\n]+\\n\\s*source:\\s*(?<depName>[^\\s]+)[\\s\\S]*?\\n\\s*tag:\\s*\"?(?<currentValue>[^\"\\s]+)\"?"
      ],
      "datasourceTemplate": "docker"
    }
  ]
}
```

## CI example (GitLab)

Together with Renovate, this closes the loop: every update is scanned and dry-run in its merge request, and mirrored once it is merged (`mirror` scans again, by digest, before copying).

```yaml
stages: [scan, validate, mirror]

default:
  image:
    name: ghcr.io/ghdrope/oci-registry-mirror:latest
    entrypoint: [""]

scan:
  stage: scan
  script: oci-registry-mirror scan
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_events"

validate:
  stage: validate
  script: oci-registry-mirror mirror --dry-run
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_events"

mirror:
  stage: mirror
  script: oci-registry-mirror mirror
  rules:
    - if: $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH
```

`REGISTRY_USERNAME` and `REGISTRY_PASSWORD` are set as masked CI/CD variables, and so are the `COSIGN_*` variables to sign the images (`COSIGN_PRIVATE_KEY` can be a "File" variable).
