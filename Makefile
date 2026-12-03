VERSION ?= $(shell git tag -l --sort=v:refname | tail -1)
GIT_COMMIT := $(shell git describe --match=NeVeRmAtCh --always --abbrev=40)
BUILD_TIME := $(shell date +"%Y-%m-%dT%H:%M:%SZ")
BRANCH := $(shell git rev-parse --abbrev-ref HEAD)

GOOS := $(shell go env GOHOSTOS)
GOARCH := $(shell go env GOHOSTARCH)
TARGET := sship-${GOOS}-${GOARCH}
OS_ARCH := ${GOOS}/${GOARCH}

BASE := github.com/wencaiwulue/sship
FOLDER := ${BASE}/cmd/sship
BUILD_DIR := ./build
OUTPUT_DIR := ./bin

# Setup the -ldflags option for go build here, interpolate the variable values
LDFLAGS=--ldflags "\
 -X ${FOLDER}/cmds.Version=${VERSION} \
 -X ${FOLDER}/cmds.GitCommit=${GIT_COMMIT} \
 -X ${FOLDER}/cmds.BuildTime=${BUILD_TIME} \
 -X ${FOLDER}/cmds.Branch=${BRANCH} \
 -X ${FOLDER}/cmds.OsArch=${OS_ARCH} \
"

GO111MODULE=on
GOPROXY=https://goproxy.cn,direct

.PHONY: all
all: sship-all

.PHONY: sship-all
sship-all: sship-darwin-amd64 sship-darwin-arm64 \
sship-windows-amd64 sship-windows-386 sship-windows-arm64 \
sship-linux-amd64 sship-linux-386 sship-linux-arm64 \
sship-android-arm64

.PHONY: sship
sship:
	make $(TARGET)

# ---------darwin-----------
.PHONY: sship-darwin-amd64
sship-darwin-amd64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship ${FOLDER}
	chmod +x $(OUTPUT_DIR)/sship
.PHONY: sship-darwin-arm64
sship-darwin-arm64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship ${FOLDER}
	chmod +x $(OUTPUT_DIR)/sship
# ---------darwin-----------

# ---------windows-----------
.PHONY: sship-windows-amd64
sship-windows-amd64:
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship.exe ${FOLDER}
.PHONY: sship-windows-arm64
sship-windows-arm64:
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship.exe ${FOLDER}
.PHONY: sship-windows-386
sship-windows-386:
	CGO_ENABLED=0 GOOS=windows GOARCH=386 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship.exe ${FOLDER}
# ---------windows-----------

# ---------linux-----------
.PHONY: sship-linux-amd64
sship-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship ${FOLDER}
	chmod +x $(OUTPUT_DIR)/sship
.PHONY: sship-linux-arm64
sship-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship ${FOLDER}
	chmod +x $(OUTPUT_DIR)/sship
.PHONY: sship-linux-386
sship-linux-386:
	CGO_ENABLED=0 GOOS=linux GOARCH=386 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship ${FOLDER}
	chmod +x $(OUTPUT_DIR)/sship
# ---------linux-----------

# ---------android-----------
# arm64 only: android/arm and android/386 require cgo (NDK) to link.
.PHONY: sship-android-arm64
sship-android-arm64:
	CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build ${LDFLAGS} -o $(OUTPUT_DIR)/sship ${FOLDER}
	chmod +x $(OUTPUT_DIR)/sship
# ---------android-----------

# ---------android app-----------
# Requires a local Android SDK (ANDROID_HOME) with NDK and gobind on PATH.
# Both mobile tools are pinned by go.mod; gomobile is run via `go tool`.
# CI (.github/workflows/android.yml) is the authoritative gate; local is
# convenience.
.PHONY: android
android:
	@test -n "$${ANDROID_HOME:-$$(ls -d ~/Library/Android/sdk 2>/dev/null)}" || { echo "ANDROID_HOME not set and no ~/Library/Android/sdk — see .github/workflows/android.yml for the CI build"; exit 1; }
	mkdir -p android/app/libs
	# -javapkg=dev.sship puts the generated classes in the Java package
	# dev.sship.mobile (gomobile appends the Go package name to the
	# prefix); without it they land in the top-level `mobile` package.
	@ANDROID_HOME=$${ANDROID_HOME:-$$HOME/Library/Android/sdk}; \
	ANDROID_NDK_HOME=$${ANDROID_NDK_HOME:-$$(ls -d "$$ANDROID_HOME"/ndk/* 2>/dev/null | sort -V | tail -1)}; \
	if [ -z "$$ANDROID_NDK_HOME" ]; then \
		echo "no NDK found under $$ANDROID_HOME/ndk — install one via the SDK manager (or let CI build)"; \
	fi; \
	export ANDROID_HOME ANDROID_NDK_HOME; \
	go tool gomobile bind -target=android/arm64 -androidapi=26 -javapkg=dev.sship -o android/app/libs/sship.aar ./pkg/mobile
	cd android && gradle assembleDebug assembleRelease $${VERSION_NAME_OVERRIDE:+-PversionNameOverride=$$VERSION_NAME_OVERRIDE} $${VERSION_CODE_OVERRIDE:+-PversionCodeOverride=$$VERSION_CODE_OVERRIDE}
# ---------android app-----------

# ---------e2e-----------
# Architecture of the docker engine the containers will run on (amd64 in CI,
# arm64 on Apple Silicon Docker Desktop). The server binary mounted into the
# container must match it.
DOCKER_GOARCH := $(shell docker version --format '{{.Server.Arch}}' 2>/dev/null)

.PHONY: test-e2e
test-e2e:
	@if [ -z "$(DOCKER_GOARCH)" ]; then \
		echo "error: docker daemon not reachable; needed for test-e2e (could not detect engine arch via 'docker version')" >&2; \
		exit 1; \
	fi
	CGO_ENABLED=0 GOOS=linux GOARCH=$(DOCKER_GOARCH) go build -o $(OUTPUT_DIR)/sship ${FOLDER}
	cd e2e && docker compose up -d --build
	go test -tags e2e -v ./e2e/ ./pkg/engine/ -count=1; rc=$$?; cd e2e && docker compose down -v; exit $$rc

.PHONY: smoke-test
smoke-test:
	./e2e/smoke.sh

# Tier-B Linux TUN smoke: the real client with a kernel TUN device inside a
# privileged docker container (docker engine with /dev/net/tun required).
.PHONY: smoke-linux
smoke-linux:
	./e2e/smoke-linux.sh
# ---------e2e-----------
