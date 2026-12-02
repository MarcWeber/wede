.PHONY: build frontend go run clean

build: frontend
	go build -o rrweb-remote-access .

frontend:
	cd frontend && npm install && npm run build

go:
	go build -o rrweb-remote-access .

run: build
	./rrweb-remote-access

clean:
	rm -rf dist rrweb-remote-access
