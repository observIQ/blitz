# Development

## Understanding the Codebase

Before contributing to blitz, we recommend reading the [Architecture Overview](architecture.md) to understand the application structure, components, and data flow. This will help you understand how different parts of the system interact and where to make changes.

## Requirements

You need Go, at least the version that `go.mod` names.

## Local Build

```bash
make build
```

## Testing

```bash
make test
```

## Changing the Environment Schema

A new field on a `datagen` identity also goes in the protobuf schema that carries
environments between processes. [Adding a field](environment-schema.md#adding-a-field)
lists the steps. After editing a `.proto` file, regenerate the Go code:

```bash
make proto
```

The same command covers the gRPC interface between Blitz and its plugins, which
[plugin-interface.md](plugin-interface.md) describes. The Python SDK has generated
code of its own, which its CI job checks. See
[its README](../sdk/python/README.md#development).

## Updating the OS Releases

The operating system releases of simulated machines are data that somebody updates by hand.
[Changing the releases](os-releases.md#changing-the-releases) says where to look and what
to check. The versions, paths and accounts of the programs on each release are data too, and
[Programs](programs.md) says how to add one.

## Adding a Data Library

To add a new data library package, create a directory under `generator/filegen/embeddedlibrary/data_library/` with your log files:

```bash
mkdir -p generator/filegen/embeddedlibrary/data_library/my-dataset
# Add your log files to generator/filegen/embeddedlibrary/data_library/my-dataset/
```

Use it with:

```bash
./blitz --generator-type=filegen --generator-filegen-source=my-dataset --output-type=stdout
```

The generator supports timestamp directives (e.g., `%Y-%m-%dT%H:%M:%SZ`) for dynamic timestamp generation.
