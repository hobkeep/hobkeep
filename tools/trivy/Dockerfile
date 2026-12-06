# Trivy, pinned by tag and digest. Dependabot (docker ecosystem, /tools/trivy)
# proposes bumps to both; review the release notes before merging.
FROM aquasec/trivy:0.77.0@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36

# Run unprivileged; the vulnerability DB cache goes to a tmpfs at /tmp.
ENV TRIVY_CACHE_DIR=/tmp/trivy
USER 65532:65532
HEALTHCHECK NONE
