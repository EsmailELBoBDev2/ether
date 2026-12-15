import { ConsoleImage } from "../../components/ConsoleImage";
import { CopyButton } from "../../components/CopyButton";
import { Drawer } from "../../components/Drawer";
import { useEffect, useId, useState } from "react";
import {
  Badge,
  Button,
  Input,
  Label,
  SettingsSection,
  buttonVariants,
} from "@braedonsaunders/appkit-ui";
import { ChevronRight } from "lucide-react";
import {
  PlexMark,
  JellyfinMark,
  EmbyMark,
  SiloMark,
  householdIcon,
  protocolMark,
} from "../../components/integration-brands";
import { StremioMark } from "../sources/marks";
import { t } from "../../i18n";

type AdapterMeta = {
  name: string;
  logo?: string;
  auth?: string;
  protocolHint?: string;
  pairing?: boolean;
  pending?: { code: string; deviceName: string; client: string; expiresAt: string }[];
};

type PairingCode = { code: string; expiresAt: string };

type Connection = {
  surface: string;
  url: string;
  username?: string;
  password?: string;
  token?: string;
  qr: string;
};
const names: Record<string, string> = {
  plex: "Plex",
  jellyfin: "Jellyfin",
  emby: "Emby",
  silo: "Silo",
  stremio: "Stremio",
  webdav: "WebDAV",
  m3u: "M3U",
  xtream: "Xtream",
};

function isSafeLogo(logo?: string): logo is string {
  return typeof logo === "string" && /^(https?:|data:image\/|\/)/.test(logo);
}

export function ConnectApps(props: { base: string; token: string; manageLogins?: boolean }) {
  // A secret belongs to one viewer, even if a mint finishes after navigation.
  return <ConnectAppsSession key={`${props.base}\u0000${props.token}`} {...props} />;
}

function ConnectAppsSession({
  base,
  token,
  manageLogins = false,
}: {
  base: string;
  token: string;
  manageLogins?: boolean;
}) {
  const [apps, setApps] = useState<string[]>([]);
  const [adapters, setAdapters] = useState<Record<string, AdapterMeta>>({});
  const [selectedApp, setSelectedApp] = useState<string>();
  const [connection, setConnection] = useState<Connection>();

  const [loadError, setLoadError] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [refreshKey, setRefreshKey] = useState(0);
  useEffect(() => {
    let active = true;
    let refresh: number | undefined;
    function load(background = false) {
      void fetch(`/ether/api${base}/apps`, { headers: { Authorization: `Bearer ${token}` } })
        .then((response) =>
          response.ok
            ? (response.json() as Promise<{
                apps: string[];
                adapters?: Record<string, AdapterMeta>;
              }>)
            : Promise.reject(),
        )
        .then((result) => {
          if (!active) return;
          setLoadError("");
          setApps(Array.isArray(result.apps) ? result.apps : []);
          const next =
            result.adapters && typeof result.adapters === "object" ? result.adapters : {};
          setAdapters(next);
          if (Object.values(next).some((adapter) => adapter.pairing)) {
            refresh = window.setTimeout(() => load(true), 10000);
          }
        })
        .catch(() => {
          if (!active) return;
          if (background) refresh = window.setTimeout(() => load(true), 10000);
          else setLoadError(t("The request could not be completed. Try again."));
        });
    }
    load();
    return () => {
      active = false;
      window.clearTimeout(refresh);
    };
  }, [base, token, refreshKey]);
  async function decide(surface: string, code: string, action: "approve" | "deny") {
    setBusy(true);
    setError("");
    try {
      const response = await fetch(
        `/ether/api${base}/apps/${encodeURIComponent(surface)}?pairing=${action}`,
        {
          method: "POST",
          headers: {
            Authorization: `Bearer ${token}`,
            "Content-Type": "application/json",
            "X-Ether-Request": "1",
          },
          body: JSON.stringify({ code }),
        },
      );
      if (!response.ok) throw new Error();
    } catch {
      setError(t("The request could not be completed. Try again."));
    } finally {
      setRefreshKey((current) => current + 1);
      setBusy(false);
    }
  }
  function appName(id: string): string {
    if (id === "xtream") return t("IPTV apps (Xtream)");
    if (names[id]) return names[id];
    const adapterName = adapters[id]?.name?.trim();
    if (adapterName) return adapterName;
    if (id.startsWith("plugin:")) return id.split(":").at(-1) || id;
    return id;
  }
  function openApp(id: string) {
    setSelectedApp(id);
    setConnection(undefined);
    setError("");
  }
  function closeDrawer() {
    if (busy) return;
    setSelectedApp(undefined);
    setConnection(undefined);
    setError("");
  }
  async function create(surface: string) {
    setConnection(undefined);
    setError("");
    setBusy(true);
    try {
      const response = await fetch(`/ether/api${base}/apps/${encodeURIComponent(surface)}`, {
        method: "POST",
        headers: { Authorization: `Bearer ${token}`, "X-Ether-Request": "1" },
      });
      if (!response.ok) {
        const body = (await response.json().catch(() => ({}))) as {
          error?: { code?: string; message?: string };
        };
        if (body.error?.code === "stremio_https_required") {
          setError(
            t(
              "Stremio needs HTTPS. Ask the server owner to give this server a secure (HTTPS) address, then try again.",
            ),
          );
          return;
        }
        if (body.error?.code === "address_unavailable") {
          setError(
            t(
              "Server address unavailable. Ask the server owner to set a reachable server address, then try again.",
            ),
          );
          return;
        }
        throw new Error();
      }
      setConnection((await response.json()) as Connection);
    } catch {
      setError(t("The request could not be completed. Try again."));
    } finally {
      setBusy(false);
    }
  }
  const visibleApps = apps.filter(
    (id) =>
      Boolean(names[id] || adapters[id] || id.startsWith("plugin:")) &&
      !(manageLogins && (id === "xtream" || adapters[id]?.auth === "query_credentials")),
  );
  if (!visibleApps.length && !loadError) return null;
  const activePending = selectedApp ? (adapters[selectedApp]?.pending ?? []) : [];
  return (
    <>
      <SettingsSection title={t("Connect apps")}>
        {visibleApps.length > 0 ? (
          <ul className="divide-y divide-border">
            {visibleApps.map((id) => {
              const pendingCount = adapters[id]?.pending?.length ?? 0;
              return (
                <li key={id}>
                  <button
                    type="button"
                    aria-label={appName(id)}
                    className="flex w-full min-w-0 items-center justify-between gap-3 px-5 py-3.5 text-left transition-colors hover:bg-surface-hover focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-primary"
                    onClick={() => openApp(id)}
                  >
                    <span className="flex min-w-0 items-center gap-3">
                      <span aria-hidden="true" className="shrink-0">
                        {id === "plex" ? (
                          <PlexMark />
                        ) : id === "jellyfin" ? (
                          <JellyfinMark />
                        ) : id === "emby" ? (
                          <EmbyMark />
                        ) : id === "silo" ? (
                          <SiloMark />
                        ) : id === "stremio" ? (
                          <StremioMark />
                        ) : isSafeLogo(adapters[id]?.logo) ? (
                          <ConsoleImage
                            src={adapters[id]?.logo}
                            alt=""
                            aria-hidden
                            className="block size-7 rounded-md object-contain"
                          />
                        ) : (
                          (protocolMark(adapters[id]?.protocolHint) ?? householdIcon(id))
                        )}
                      </span>
                      <span className="min-w-0 truncate text-sm font-medium text-fg">
                        {appName(id)}
                      </span>
                      {pendingCount > 0 ? (
                        <Badge variant="warning" className="shrink-0">
                          {t("Waiting for approval")}
                        </Badge>
                      ) : null}
                    </span>
                    <ChevronRight
                      size={16}
                      aria-hidden="true"
                      className="shrink-0 text-fg-subtle"
                    />
                  </button>
                </li>
              );
            })}
          </ul>
        ) : null}
        {loadError ? (
          <p role="alert" className="px-5 py-4 text-sm text-danger">
            {loadError}
          </p>
        ) : null}
      </SettingsSection>
      <Drawer
        open={Boolean(selectedApp)}
        onClose={closeDrawer}
        title={connection ? t("Connection created") : selectedApp ? appName(selectedApp) : ""}
        description={connection ? appName(connection.surface) : undefined}
        size="lg"
        footer={
          selectedApp === "plex" ? (
            <>
              <Button variant="outline" type="button" onClick={closeDrawer}>
                {t("Close")}
              </Button>
              <a
                className={buttonVariants({ variant: "default" })}
                href="https://app.plex.tv"
                target="_blank"
                rel="noreferrer"
              >
                {t("Open Plex")}
              </a>
            </>
          ) : connection ? (
            <>
              {connection.surface === "stremio" ? (
                <a
                  className={buttonVariants({ variant: "outline" })}
                  href={connection.url.replace(/^https?:\/\//, "stremio://")}
                >
                  {t("Open in Stremio")}
                </a>
              ) : null}
              <Button type="button" onClick={closeDrawer}>
                {t("Done")}
              </Button>
            </>
          ) : selectedApp ? (
            <>
              <Button variant="outline" type="button" disabled={busy} onClick={closeDrawer}>
                {t("Cancel")}
              </Button>
              <Button type="button" disabled={busy} onClick={() => void create(selectedApp)}>
                {t("Create connection")}
              </Button>
            </>
          ) : undefined
        }
      >
        {selectedApp === "plex" ? (
          <p className="text-sm text-fg-muted">
            {t("Sign in with your Plex account to connect to this server.")}
          </p>
        ) : connection ? (
          <div className="min-w-0 space-y-5">
            <p className="text-sm text-fg-muted">{t("This secret is shown only once.")}</p>
            <ConnectionField label={t("Server URL")} value={connection.url} />
            {connection.username && (
              <ConnectionField label={t("Username")} value={connection.username} />
            )}
            {connection.password && (
              <ConnectionField label={t("Password")} value={connection.password} />
            )}
            {connection.token && <ConnectionField label={t("Token")} value={connection.token} />}
            {adapters[connection.surface]?.pairing && (
              <PairingCodeField
                key={connection.surface}
                base={base}
                surface={connection.surface}
                token={token}
              />
            )}
            {connection.qr && <ConnectionQR key={connection.qr} src={connection.qr} />}
          </div>
        ) : selectedApp ? (
          <div className="min-w-0 space-y-5">
            <p className="text-sm text-fg-muted">
              {t(
                "Create a new connection to get your server address and sign-in details for {app}.",
                { app: appName(selectedApp) },
              )}
            </p>
            {activePending.length > 0 ? (
              <div className="divide-y divide-border border-y border-border">
                {activePending.map(({ code, deviceName, client }) => (
                  <div
                    key={code}
                    className="flex flex-wrap items-center justify-between gap-3 py-3"
                  >
                    <div className="min-w-0 break-words text-sm text-fg-muted">
                      <div>
                        {t("Waiting for approval")}
                        {": "}
                        {deviceName || client || t("Unknown device")}
                      </div>
                      <div>
                        {t("Code")}
                        {": "}
                        <span className="font-mono text-fg">{code}</span>
                      </div>
                    </div>
                    <div className="flex gap-2">
                      <Button
                        size="sm"
                        variant="outline"
                        disabled={busy}
                        onClick={() => void decide(selectedApp, code, "deny")}
                      >
                        {t("Deny")}
                      </Button>
                      <Button
                        size="sm"
                        disabled={busy}
                        onClick={() => void decide(selectedApp, code, "approve")}
                      >
                        {t("Approve")}
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
            ) : null}
            {error ? (
              <p role="alert" className="text-sm text-danger">
                {error}
              </p>
            ) : null}
          </div>
        ) : null}
      </Drawer>
    </>
  );
}

function ConnectionQR({ src }: { src: string }) {
  const [visible, setVisible] = useState(false);
  return (
    <div hidden={!visible} className="rounded-xl border border-border bg-white p-4">
      <img
        src={src}
        alt={t("QR code for the server address")}
        width={192}
        height={192}
        className="mx-auto block max-w-full"
        onLoad={(event) => setVisible(event.currentTarget.naturalWidth > 1)}
        onError={() => setVisible(false)}
      />
    </div>
  );
}

function PairingCodeField({
  base,
  surface,
  token,
}: {
  base: string;
  surface: string;
  token: string;
}) {
  const [pairingCode, setPairingCode] = useState<PairingCode>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    if (!pairingCode) return;
    const timer = window.setTimeout(
      () => setPairingCode(undefined),
      Math.max(0, Date.parse(pairingCode.expiresAt) - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [pairingCode]);
  async function create() {
    setError("");
    setBusy(true);
    try {
      const response = await fetch(
        `/ether/api${base}/apps/${encodeURIComponent(surface)}?pairing=code`,
        { method: "POST", headers: { Authorization: `Bearer ${token}`, "X-Ether-Request": "1" } },
      );
      if (!response.ok) throw new Error();
      setPairingCode((await response.json()) as PairingCode);
    } catch {
      setError(t("The request could not be completed. Try again."));
    } finally {
      setBusy(false);
    }
  }
  return (
    <div className="space-y-2">
      {pairingCode ? (
        <ConnectionField label={t("One-time code")} value={pairingCode.code} />
      ) : (
        <Button variant="outline" disabled={busy} onClick={() => void create()}>
          {t("Create one-time code")}
        </Button>
      )}
      {error && <p role="alert">{error}</p>}
    </div>
  );
}

function ConnectionField({ label, value }: { label: string; value: string }) {
  const id = useId();
  return (
    <div className="min-w-0 space-y-2">
      <Label htmlFor={id}>{label}</Label>
      <div className="flex min-w-0 items-center gap-2">
        <Input
          id={id}
          readOnly
          value={value}
          className="min-w-0 flex-1 font-mono text-sm"
          onFocus={(event) => event.currentTarget.select()}
        />
        <CopyButton label={`${t("Copy")}: ${label}`} value={value} />
      </div>
    </div>
  );
}
