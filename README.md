# Izena PowerDNS connector

A WASI connector for PowerDNS Authoritative 5.x. It manages zones, RRsets,
DNSSEC, and SOA serial policies through Izena. Catalog zones are read-only.
Before replacing or deleting an RRset, the connector checks the zone kind
and confirms write support across the configured backends.

Transfer secondaries allow local administration and supported AXFR retrieval.
RRsets, including the SOA, must be edited at a writable source. Master and
slave roles and complete primary address sets are reported from PowerDNS
zone responses, without an extra discovery request. The connector checks
the returned role and all transfer addresses on secondary creation. Native
zones do not establish transfer relationships.

Interchangeable management endpoints require the same writable database and
immediate visibility of changes. For ordinary native and primary zones the
connector supports a whole-zone [cache flush](https://doc.powerdns.com/authoritative/http-api/cache.html)
using the absolute apex from the live response. It excludes root, variants
and ambiguous names. This does not guarantee propagation to other resolvers,
DNSSEC key caches or nodes outside the writing registration.

The default limit is 100 requests per second with a burst of 20 per
origin. Ordinary zone reads can reuse backend feature flags for three
seconds. Explicit refreshes and write checks always use live data.

## Development

```sh
make test
make test-integration-fixtures
make build
```

`make test-integration-fixtures` runs PowerDNS 5.0 and 5.1 in sequence.
Two local listeners share a disposable PostgreSQL 16 database initialized
with the schema bundled in the server image. This exercises peer management
visibility and positive and negative DNS cache entries independently of the
primary and secondary transfer pair. Only loopback ports are published.
Set `PDNS_VERSION=5.0` or `PDNS_VERSION=5.1` to run a single version.

`make build` writes the Wasm artifact and its `.sha256` file. Run
`make artifact-path` for the artifact path and `make help` for other commands.

## License

[Apache License 2.0](LICENSE)
