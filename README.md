# oci-registry-mirror

A CLI that mirrors the container images your infrastructure depends on from public registries into your private registry, and scans them for vulnerabilities on the way.

Pulling straight from Docker Hub means rate limits and images nobody has checked. This tool keeps a list of the images you use in one file, scans them with [Trivy](https://github.com/aquasecurity/trivy), and copies them with [skopeo](https://github.com/containers/skopeo), so vulnerable images never reach your registry.

## Requirements

`skopeo` and `trivy` in the `PATH`, or use the container image, which includes both:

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
- With several versions of the same image, `latest` points to the highest one, so adding an older version doesn't move it back. If a tag isn't a version (e.g. `bookworm`), `latest` is left alone for that image.
- With `--dry-run` nothing is scanned or copied, but the source and destination are still checked, so wrong credentials fail the run.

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

`REGISTRY_USERNAME` and `REGISTRY_PASSWORD` are set as masked CI/CD variables.
