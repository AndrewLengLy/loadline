VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: test build image clean

test:
	gofmt -l . | (! grep .)
	go vet ./...
	go test -race -cover ./...

build:
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o dist/loadline .

image: build
	cp /etc/ssl/certs/ca-certificates.crt dist/
	docker build -t loadline:$(VERSION) .

clean:
	rm -rf dist coverage.out
