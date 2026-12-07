# Probe image for the egress test (docker_integration_test.go). The test
# reads the FROM line and runs that image directly; this file exists so
# Dependabot keeps the digest current. The test runs it with the same
# user and no capabilities.
FROM busybox:1.38.0@sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4
USER 65534:65534
HEALTHCHECK NONE
