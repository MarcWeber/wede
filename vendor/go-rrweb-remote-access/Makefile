.PHONY: build frontend go run test clean

build: frontend
	go build -o rrweb-remote-access ./cmd/demo

frontend:
	cd frontend && npm install && npm run build

go:
	go build -o rrweb-remote-access ./cmd/demo

run: build
	./rrweb-remote-access

test:
	go test ./...

clean:
	rm -rf dist rrweb-remote-access name-cache
