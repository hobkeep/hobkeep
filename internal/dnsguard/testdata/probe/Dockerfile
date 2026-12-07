# Probe image for the egress test (docker_integration_test.go). The test
# reads the FROM line and runs that image directly; this file exists so
# Dependabot keeps the digest current. The test runs it with the same
# user and no capabilities.
FROM busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
USER 65534:65534
HEALTHCHECK NONE
