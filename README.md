# OpenIris
open-source replacement for [Iris | Чат-менеджер](https://t.me/@iris_cm_bot)

## using
- [telego](https://github.com/mymmrac/telego)
- [kdl](https://kdl.dev) with [kdl-go](https://github.com/sblinch/kdl-go) 
- golang
- ai--

## Iris compatibility

Partial command compatibility and remaining work: [docs/iris-compatibility.md](docs/iris-compatibility.md).
Not all features from the original Iris command reference are implemented.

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
