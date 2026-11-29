# Settings for the shared Makefile, .make/go.mk: a copy of
# https://github.com/ghdrope/templates-ci/blob/main/make/go.mk.
# Don't edit .make/go.mk here; update it with `make update-go-mk`.
# Run `make help` to list the targets.

PROJECT_NAME := oci-registry-mirror
MIN_COVERAGE := 85.0

include .make/go.mk
