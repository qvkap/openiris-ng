# OpenIris
open-source replacement for [Iris | Чат-менеджер](https://t.me/@iris_cm_bot)

## using
- [telego](https://github.com/mymmrac/telego)
- [kdl](https://kdl.dev) with [kdl-go](https://github.com/sblinch/kdl-go) 
- golang
- [Ollama](https://ollama.com/) (optional, local chat)

## Iris compatibility

Partial command compatibility and remaining work: [docs/iris-compatibility.md](docs/iris-compatibility.md).
Not all features from the original Iris command reference are implemented.

## Quote stickers

Reply with `/q` to create a locally rendered WebP quote sticker; `/q p` sends PNG,
`/q i` sends a PNG file, `/q 3` uses recent messages from the same topic.
Colors, reply context and per-chat personal anonymization: `/q help` or
[docs/quotes.md](docs/quotes.md). No external quote-api, Node.js or MongoDB required.

## Local chat by mention or reply

Run Ollama on the bot host at `127.0.0.1:11434` (start `ollama serve` if it
isn't running), then run `ollama pull qwen3:4b-instruct` once. No API key is needed.
In a Telegram group, start a text message with the bot's actual username,
for example `@your_bot привет`, or reply directly to a message from the bot.
Commands such as `/q` still work on replies. The bot must receive group messages
(admin rights or group privacy disabled via BotFather). It replies in the same topic.

Iris speaks informal Russian with a sharp tongue and a soft spot for Linux.
Common insults trigger local one-liners even without an address. This is a word
list, so it can miss slang and react to a quoted insult. Filters and commands
take precedence. Unaddressed messages never invoke external tools. Qwen only
sees the current prompt and, for vision, its attached image. No conversation
history, sender details or quoted message are passed to Qwen. Existing group
moderation, quote cache and XMPP relay still apply.

OpenIris requests two CPU threads, 2048 context tokens, up to 768 output tokens
and no thinking. Text generation uses temperature 0.2. At the token limit it keeps complete sentences when possible
and adds a notice. Long answers are split for Telegram. The timeout is three
minutes per generation. Each Telegram user can have one pending or active request
across groups. Two generations can run concurrently; additional users receive
a queue acknowledgement and their requests wait for a free worker. Python/OCR
and search have separate worker pools. Set `OLLAMA_NUM_PARALLEL=2` on the server.
The model stays warm for five minutes. Use `-дк ии` to disable chat or `+дк ии`
to enable it.

On Alpine with OpenRC, the optional `ollama.openrc` service runs Ollama as
the `ollama` system user, binds to loopback, disables cloud features and pins
the process and its children to the selected CPUs with nice level 15. It needs
`/usr/bin/taskset`, `nproc` and `/usr/bin/ollama`. Install the script as
`/etc/init.d/ollama` (mode 0755). The default is the last logical CPU. To use
two cores, set e.g. `ollama_cpu=5,7` in `/etc/conf.d/ollama` after checking
which logical CPUs belong to different cores on your machine.
Start the service before pulling the model; enable it with `rc-update add ollama default`.
On Alpine 3.25 with `ollama-0.17.7-r1`, check `ldd /usr/lib/ollama/libggml-cpu-haswell.so`
if inference is unusually slow. If the package is missing `libggml-base.so.0`
and `readelf -d /usr/lib/ollama/libggml-base.so` confirms that exact SONAME,
restore the missing link with `doas ln -s libggml-base.so /usr/lib/ollama/libggml-base.so.0`
and restart Ollama. This lets the runner load the optimized CPU backend.

To test the local model without contacting Telegram, run
`OPENIRIS_TEST_OLLAMA_PORT=11434 go test ./internal/openiris -run '^TestMentionChatLocalQwen$' -count=1 -v`.

### Chat tools

Use the leading mention or reply to Iris. The bot chooses tools from the user's
message only. Model output, images and search results cannot trigger another tool.

- `@your_bot найди в интернете Linux` or `@your_bot поиск Linux`: sends the
  query (one line, up to 300 UTF-16 units) to Mwmbl and Russian Wikipedia in
  parallel. Returns up to three snippets and links, without visiting those links.
  Never put confidential data in a search query.
- Attach a photo, JPEG, PNG or WebP (5 MiB, 12 MP maximum) with the caption
  `@your_bot что здесь?`. Install the local vision model with `ollama pull qwen3-vl:2b`.
  The service loads one model at a time, so switching models adds latency.
  While processing, the bot shows the Telegram typing indicator. If Telegram
  drops a file lookup, the bot retries and can use another available photo size.
  For text, caption the image `@your_bot прочитай текст` to run local OCR
  (`apk add tesseract-ocr tesseract-ocr-data-rus tesseract-ocr-data-eng`).
- `@your_bot py print(6 * 7)` or attach a UTF-8 `.py` file (up to 16 KiB) with
  `@your_bot запусти`. Runs CPython under Wasmtime with no network, inherited
  environment or host directories except the read-only Python standard library.
  Limits: 3 seconds, 64 MiB of WebAssembly linear memory, 5 billion fuel units,
  8 KiB of output. Some native modules and third-party packages are unavailable.

For Python on Alpine, install `wasmtime` (tested with 50.0.1) and use a trusted
[CPython WASI build](https://github.com/brettcannon/cpython-wasi-build/releases/tag/v3.15.3).
Verify `python-3.15.3-wasi_sdk-33.zip` against the release SHA-256 before
extracting it. As an unprivileged user in the extracted directory, run
`wasmtime compile -W fuel=5000000000 -o python.cwasm python.wasm`.
Install `python.cwasm`, `LICENSE` and `lib/` under `/usr/local/lib/openiris-python/`
as root, with directories mode 0755 and files 0644. The bot must run unprivileged
and have no write access to this tree. Recompile after upgrading Wasmtime.
Never install user-provided precompiled modules. There is no native Python fallback.

To exercise the local Python runtime, OCR, vision and a live web search for Linux:
`OPENIRIS_TEST_TOOLS=1 go test ./internal/openiris -run '^TestMention(InstalledTools|LocalVision)$' -count=1 -v`.

## running
Native build dependencies: C compiler, `pkg-config`, OpenSSL 3, SQLite 3, and
`libsignal-protocol-c` (including development headers). On Gentoo:

```bash
sudo emerge --oneshot net-libs/libsignal-protocol-c dev-libs/openssl dev-db/sqlite
```

1. copy `cfg.kdl.example` to `cfg.kdl`
2. define `token` and `allowed-chat-id`
3. execute:

```bash
go run ./cmd/openiris/main.go
```
