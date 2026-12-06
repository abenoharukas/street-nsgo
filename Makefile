BIN := street-nsgo

.PHONY: run build clean fmt

run: build
	./$(BIN)

build:
	go build -o $(BIN) .

fmt:
	gofmt -w .

clean:
	rm -f $(BIN)
