# AGENTS.md

This is an independent Go repository for the Huginn Bot API. The workspace root
is not a Git repository. Run Git commands in this directory.

Huginn Messenger is the Git submodule `third_party/huginn-messenger`, pinned to
the published Go RNS core from its `main` branch. `make core` and `make all`
initialize the recorded gitlink with `git submodule update --init --recursive
--checkout` and compile its C ABI shared library. Do not use `--remote`: builds
must use the reviewed gitlink, even though main also includes RNS. Local core edits
stop the update; do not discard them. Use `make docker-build` or `make docker-up` before creating the
Docker build context. For direct Docker commands, run `make core-update` first.
CI builds both images from the tested pinned revision. Change the gitlink
explicitly when upgrading core, and keep the Go toolchains aligned.
Do not commit generated shared libraries. Keep the `internal/core` adapter in
sync with the submodule's `bridge.go`.

Before submitting Go changes, run `go fmt ./...`, `go test ./...`, and
`git diff --check`. For C ABI or packaging changes, also run `make all`.
Run `make test-native` to test the adapter with a freshly compiled core.
The RNS REST integration test additionally requires HUGINN_RNS_MUNINN and
HUGINN_RNS_BOT to point to built executables. CI builds the pinned Muninn fixture
and runs this test with two separate Bot API processes.

Never log API tokens, private keys, message contents, TURN credentials, or paths
that may contain secrets. Runtime databases, uploads, `.env`, binaries, and
shared libraries must remain untracked.
