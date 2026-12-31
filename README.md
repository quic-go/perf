# quic-go perf

This is a (partial) implementation of the [QUIC Perf Protocol](https://datatracker.ietf.org/doc/html/draft-banks-quic-performance-00).

## Usage

Choose a command: `server`, `throughput`, or `handshake`. Use `--help` after a command to see its options.

### Server
```commandline
go run cmd/main.go server --address=0.0.0.0:<server port>
```

A pprof endpoint is available at port 6060.

### Throughput client
```commandline
go run cmd/main.go throughput --address=<server ip>:<server port> --upload-bytes=<N> --download-bytes=<M>
```

A pprof endpoint is available at port 6061.

With `--connect-ip`, the transfer uses a TCP connection in a CONNECT-IP tunnel, which sends its packets in QUIC datagrams.
This only works on Linux, between two hosts, and needs to be enabled on both of them:
```commandline
go build -tags connectip -o perf ./cmd && sudo setcap cap_net_admin=ep perf
```

### Handshakes per second
```commandline
go run cmd/main.go handshake --address=<server ip>:<server port> --concurrency=64 --duration=30s
```

The client repeatedly connects and closes without resumption or application data.
By default, it runs 16 concurrent handshakes per CPU for 12 seconds.
JSON reports successful, failed, and incomplete handshakes, plus HPS. Only client
completions before the deadline count; setup and final cleanup are excluded.
A run with no successful handshakes exits with an error.

The server uses an ECDSA P-384 certificate.
Disable key logging and qlog for performance measurements.

## Key exchange and cipher suite

Client and server only support X25519MLKEM768, so connecting to a peer without it fails.
The cipher suite can't be configured in crypto/tls. On CPUs with AES instructions, the
server picks AES-128-GCM. The JSON output contains the key exchange and cipher suite used.
