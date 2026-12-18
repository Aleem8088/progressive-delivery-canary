# Security

This is a portfolio/demo project, not a supported product. If you find a
security problem in it (for example in the workflows, the container image or
the chart defaults), please open a private report through GitHub's
"Report a vulnerability" button on the Security tab rather than a public issue.

What is in place:

- GitHub Actions: `permissions: {}` at the top, read-only `contents` per job,
  every action pinned to a commit SHA, `persist-credentials: false`, no
  untrusted input interpolated into `run:` steps.
- Container: multi-stage build, distroless static base pinned by digest, runs
  as UID 65532, no shell.
- Chart: non-root, read-only root filesystem, all capabilities dropped,
  `RuntimeDefault` seccomp, no service account token mounted.
- Dependabot keeps actions, Go modules and base images current.
