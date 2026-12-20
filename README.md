# Izena PowerDNS connector

A WASI connector for PowerDNS Authoritative 5.x. It manages zones, RRsets,
DNSSEC, and SOA serial policies through Izena. Catalog zones are read-only.
Before replacing or deleting an RRset, the connector checks the zone kind
and confirms write support across the configured backends.

## Development

```sh
make test
make test-integration-fixtures
make build
```

`make test-integration-fixtures` runs PowerDNS 5.0 and 5.1 in sequence.
Set `PDNS_VERSION=5.0` or `PDNS_VERSION=5.1` to run a single version.

`make build` writes the Wasm artifact and its `.sha256` file. Run
`make artifact-path` for the artifact path and `make help` for other commands.

## License

[Apache License 2.0](LICENSE)
