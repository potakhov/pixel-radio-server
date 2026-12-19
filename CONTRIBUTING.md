# Contributing

Bug reports and pull requests are welcome. For anything bigger than a fix, open an issue first, so we can agree on
the shape before you spend the time.

## Building and testing

```bash
go vet ./... && go test -race ./...          # the server; the tests never touch the network
cd analyzer && uv sync && uv run python -m unittest test_analyze test_graph test_scan test_watch
```

A development server against your own music (the database goes to `./dev-data`, which git ignores):

```bash
PORT=8088 DATA_DIR=./dev-data MUSIC_ROOT=/path/to/music go run ./cmd/pixel-radio
cd analyzer && DATA_DIR=../dev-data-analyzer SERVER_URL=http://localhost:8088 \
  WORKER_TOKEN_FILE=../dev-data/worker-token MUSIC_ROOT=/path/to/music uv run python watch.py
```

The analyzer runs on a GPU with `uv run python analyze.py --gpu` (onnxruntime-gpu), useful for a first pass over a big
library.

## Conventions

- Go: the standard library first; a new dependency needs a reason.
- The web player is plain JavaScript modules, no build step.
- Recommender changes start in the prototype (`analyzer/station.py`), get judged there and with `pixel-radio replay`,
  then are ported to `internal/radio`; keep the weights in step.
- `art/make.py` writes every icon; change a source and rerun it, never edit its outputs.
- The name "Pixel Radio" and the Pixel artwork aren't MIT-licensed (NOTICE): a fork that ships apps or a hosted
  service needs its own.

By contributing you agree that your contribution is licensed under the MIT License.
