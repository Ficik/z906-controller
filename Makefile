PREFIX ?= /usr/local
BIN    := $(PREFIX)/bin

.PHONY: build build-pi32 build-pi64 install uninstall clean

build:
	go build -buildvcs=false -o bin/z906d   ./cmd/z906d
	go build -buildvcs=false -o bin/z906ctl ./cmd/z906ctl

# Raspberry Pi, 32-bit Raspberry Pi OS (ARMv7 — Pi 2B, Pi 3/4 on 32-bit OS).
build-pi32:
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 \
		go build -buildvcs=false -o bin/z906d-pi32   ./cmd/z906d
	GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 \
		go build -buildvcs=false -o bin/z906ctl-pi32 ./cmd/z906ctl

# Raspberry Pi, 64-bit Raspberry Pi OS (ARM64 — Pi 3/4/5 on 64-bit OS).
build-pi64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
		go build -buildvcs=false -o bin/z906d-pi64   ./cmd/z906d
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
		go build -buildvcs=false -o bin/z906ctl-pi64 ./cmd/z906ctl

install: build
	install -Dm755 bin/z906d   $(DESTDIR)$(BIN)/z906d
	install -Dm755 bin/z906ctl $(DESTDIR)$(BIN)/z906ctl
	install -Dm644 packaging/z906d.service \
		$(DESTDIR)/etc/systemd/system/z906d.service

uninstall:
	rm -f $(DESTDIR)$(BIN)/z906d $(DESTDIR)$(BIN)/z906ctl
	rm -f $(DESTDIR)/etc/systemd/system/z906d.service

clean:
	rm -rf bin
