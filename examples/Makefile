# Every numbered directory is an independent Go module; run it from inside its
# own directory. GOWORK is forced off so the surrounding repository's go.work
# (if any exists elsewhere) can never leak into an example build.
EXAMPLES := $(sort $(wildcard */go.mod))
DIRS := $(patsubst %/go.mod,%,$(EXAMPLES))

export GOWORK := off

.PHONY: list build run tidy clean

list:
	@printf '%s\n' $(DIRS)

build:
	@set -e; for d in $(DIRS); do echo ">>> build $$d"; (cd $$d && go build -o /dev/null .); done

run:
	@set -e; for d in $(DIRS); do echo ""; echo ">>> run $$d"; (cd $$d && go run .); done

tidy:
	@set -e; for d in $(DIRS); do echo ">>> tidy $$d"; (cd $$d && go mod tidy); done

clean:
	@find . -maxdepth 2 -type f -name 'example[0-9][0-9]' -delete
