.PHONY: test coverage

test:
	go test ./...

coverage:
	go test ./... -coverprofile=coverage.out
	go tool cover -func=coverage.out > coverage.txt
	go tool cover -html=coverage.out -o coverage.html
