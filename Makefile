# check runs every test and build check. Run it on Linux and on a Mac before
# each release, because the tests do not run on each push. The Linux run needs
# dbus-daemon for the end-to-end tray test.
.PHONY: check
check:
	test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	go vet ./...
	go mod tidy -diff
	go test -count=1 ./...
	go test -count=1 -race ./...
ifneq ($(shell go env GOOS),darwin)
	CGO_ENABLED=0 go build -o /dev/null ./cmd/tailmix-tray
	GOOS=darwin CGO_ENABLED=0 go vet ./internal/daemon ./internal/desktop ./internal/icon
endif
	for os in freebsd openbsd netbsd windows; do \
	  GOOS=$$os go vet ./... && GOOS=$$os go build -o /dev/null ./cmd/tailmix-tray || exit 1; \
	done
