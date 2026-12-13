#!/usr/bin/env bash
# Fork-only: builds the Vela web client from the fork's Vela branch on top of the
# official signed Vela release the server would otherwise install. The official
# package supplies the verified player payload; the fork branch supplies the app
# bundle and built-in skins. Output: $1 (a directory Ether serves as /vela).
set -euo pipefail
out="$1"
: "${VELA_REPO:?}" "${VELA_REF:?}" "${VELA_BASE_VERSION:?}"
work="${RUNNER_TEMP:-/tmp}/fork-vela"
rm -rf "$work" && mkdir -p "$work/base" "$work/export"

gh release download "v${VELA_BASE_VERSION}" -R braedonsaunders/vela -D "$work" \
  -p "vela-${VELA_BASE_VERSION}.tar.gz" -p "vela-${VELA_BASE_VERSION}.manifest.json"
want="$(jq -r .archive.sha256 "$work/vela-${VELA_BASE_VERSION}.manifest.json")"
echo "${want}  $work/vela-${VELA_BASE_VERSION}.tar.gz" | sha256sum -c -
tar -xzf "$work/vela-${VELA_BASE_VERSION}.tar.gz" -C "$work/base"
digest="$(jq -r .digest "$work/base/PLAYER-ASSETS-MANIFEST.json")"
test -d "$work/base/player/$digest"

git clone --quiet --depth 1 --branch "$VELA_REF" "https://github.com/${VELA_REPO}.git" "$work/src"
cd "$work/src"
bun install --frozen-lockfile
bun run typecheck
bun test ./packages/core ./packages/skin
bun run check:skins
export NODE_ENV=production VELA_WEB_BASE=/vela EXPO_PUBLIC_VELA_APP_VERSION="${VELA_BASE_VERSION}" EXPO_PUBLIC_VELA_PLAYER_ASSETS="$digest"
bun apps/vela/scripts/assets.ts
(cd apps/vela && node ../../node_modules/expo/bin/cli export --platform web --output-dir "$work/export")
grep -q '/vela/manifest.webmanifest' "$work/export/index.html"
bun tools/skin-documents.ts "$work/export/skins"

rm -rf "$out" && cp -a "$work/base" "$out"
rm -rf "$out/_expo" "$out/skins"
cp -a "$work/export/_expo" "$work/export/skins" "$out/"
cp "$work/export/index.html" "$out/index.html"
if [ -d "$work/export/assets" ]; then mkdir -p "$out/assets" && cp -a "$work/export/assets/." "$out/assets/"; fi

# The service worker lists the shell's files with their hashes: rebuild it for the new bundle.
cat > "$work/src/tools/release/fork-sw.ts" <<'TS'
import { readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { inventory, sha256 } from './inventory';
const [dist, version, digest] = process.argv.slice(2);
const routes = JSON.parse(await readFile(join(dist, 'routes.json'), 'utf8'));
const staticFiles = (await inventory(dist)).filter(file => file.path !== 'sw.js');
const shell = {
  version, digest: sha256(JSON.stringify(staticFiles)), offlineUrl: '/vela/offline.html', routes: routes.routes,
  files: staticFiles.filter(file => file.path === 'offline.html').map(file => ({ url: `/vela/${file.path}`, sha256: file.sha256 })),
  offline: {
    entry: staticFiles.filter(file => file.path === 'index.html').map(file => ({ url: `/vela/${file.path}`, sha256: file.sha256 }))[0],
    routes: ['/vela/downloads', '/vela/watch/:id'],
  },
  staticFiles: staticFiles.filter(file => file.path.startsWith('_expo/static/') || file.path.startsWith('assets/')
    || file.path.startsWith(`player/${digest}/`) || file.path.startsWith('skins/') && file.path !== 'skins/catalog.json')
    .map(file => ({ url: `/vela/${file.path}`, sha256: file.sha256 })),
};
const worker = (await readFile(join(import.meta.dir, 'sw.js'), 'utf8')).replace('const shell = __VELA_SHELL__;', `const shell = ${JSON.stringify(shell)};`);
if (worker.includes('__VELA_SHELL__')) throw new Error('sw.js template changed');
await writeFile(join(dist, 'sw.js'), worker);
TS
bun tools/release/fork-sw.ts "$out" "${VELA_BASE_VERSION}" "$digest"
printf '{"version":"%s+fork"}\n' "${VELA_BASE_VERSION}" > "$out/app.version.json"
# Ether runs as an unprivileged user: everything must be world-readable.
chmod -R u+rwX,go+rX,go-w "$out"
test -s "$out/index.html" && test -s "$out/sw.js"
echo "Fork Vela web: $(find "$out" -type f | wc -l) files from ${VELA_REPO}@${VELA_REF} on ${VELA_BASE_VERSION}"
