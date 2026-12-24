## How it's set up

A program in Go, without a page or an address: a command, a tool for the terminal, or a service.

| File | What it is |
|---|---|
| `main.go` | `main` only reports errors. `run` is the program: arguments in, output out. |
| `main_test.go` | Tests call `run` like a shell does. |

- `go run .` starts it, `go test ./...` runs the tests. Beside the conversation, the owner sees `go vet` and `go test`, run again whenever a file changes. The program itself is tried in the Shell tab.
- The greeting is only there to show how the parts fit together. Replace it.
- When `main.go` gets long, move parts into packages below `internal/`, one for each thing the program knows about.
- The standard library first: `flag`, `log/slog`, `encoding/json` and `net/http` go a long way.
- An error says what was tried: `fmt.Errorf("reading %s: %w", path, err)`. Results go to standard output, everything else to standard error.
- What runs for long takes a `context.Context` and ends cleanly on Ctrl+C (`signal.NotifyContext`).
- `CGO_ENABLED=0 go build` makes one file that runs on any Linux of the same kind, so the owner can copy it out of the project's folder.
