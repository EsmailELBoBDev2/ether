# Blu-ray Java runtime release

Ether ships DVD and standard Blu-ray (HDMV) menus in the normal server build. The optional Blu-ray Java (BD-J) runtime is a separate release attachment: it is not included in an Ether download and is fetched only when an owner turns on **Playback → Streams & transcoding → Disc menus → Blu-ray Java menus**.

## Build the bundles

Build on each target with a full OpenJDK 17 and `tools/bdj-sidecar/build.sh`. The current sidecar recipe supports `linux-amd64` and `darwin-arm64`; other platforms stay unavailable in the console until the build script supports and produces their artifact. Each archive must be named `ether-bdj-<os>-<arch>.tar.gz` and retain the bundle root layout produced by the script (`ether-bdj-sidecar`, `jre/`, `lib/`, `jars/`, `fonts/`, `licenses/`, and source/license notices).

Attach the archives to the same GitHub release as Ether. Do not put them inside the normal Ether packages.

## Bake the manifest into Ether

Before building the Ether release, run:

```sh
python3 scripts/generate-bdj-manifest.py \
  --version 1.3.4-ether.1 \
  --base-url https://github.com/braedonsaunders/ether/releases/download/vX.Y.Z \
  --dist dist/bdj
```

The script validates the archive paths and required runtime members, then writes `internal/disc/bdj/manifest.json` with each attachment URL, compressed and unpacked sizes, and SHA-256. Commit that generated manifest as part of the release preparation. Release builds embed it; no workflow change is required.

When a later Ether build embeds a different runtime version, servers with Java menus enabled download and atomically install that version. Servers with the setting off do nothing. Downloads use Ether's normal outbound HTTP transport and are verified before the new immutable version directory becomes active.

`ETHER_BDJ_BUNDLE` remains the operator escape hatch for a trusted, externally managed bundle. When set, Ether does not download or remove a runtime and shows the setting as **Provided by the host**.
