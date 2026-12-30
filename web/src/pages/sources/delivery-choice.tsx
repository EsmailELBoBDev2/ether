import { toast } from "@braedonsaunders/appkit-ui";
import { useState } from "react";
import { MutationError } from "../../components/feedback";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { useAsync } from "../../lib/hooks";
import type { EtherConfig, MediaDelivery } from "../../lib/types";
import { SchemaField } from "../settings/SchemaForm";

/** What "Like the server" is called while the field is edited; never saved. */
const SERVER = "server";

function deliveryHelp(kind: string, service: string): string {
  const help = [
    t("Applies to every {service} account.", { service }),
    t("With Auto or Redirect, {service} sees the viewer's address.", { service }),
    kind === "realdebrid"
      ? t("It can block an account used from several addresses at once.")
      : "",
  ];
  return help.filter(Boolean).join(" ");
}

/** How one debrid service's files reach the player, saved as soon as it is picked. */
export function DeliveryChoice({ kind, service }: { kind: string; service: string }) {
  const config = useAsync(() => api.getConfig(), []);
  const [error, setError] = useState<unknown>(null);
  const [saving, setSaving] = useState(false);
  const server: EtherConfig["server"] | undefined = config.data?.server;
  if (!server) return null;
  // The server's own setting covers add-ons and Debridge. Every other service
  // relays until it is chosen here, so for those nothing saved is Relay.
  const unset = kind === "debridge" ? SERVER : "relay";

  async function choose(value: string) {
    setSaving(true);
    setError(null);
    try {
      // The section is saved whole, so start from what is saved now.
      const { server } = await api.getConfig();
      const modes = { ...server.mediaDeliveryProviders };
      if (value === unset) delete modes[kind];
      else modes[kind] = value as MediaDelivery;
      await api.putSection("server", { ...server, mediaDeliveryProviders: modes });
      toast.success(t("Settings saved"));
      await config.reload();
    } catch (e) {
      setError(e);
    } finally {
      setSaving(false);
    }
  }

  return (
    <div className="rounded-md border border-border">
      <SchemaField
        def={{
          key: "mediaDeliveryProviders",
          label: t("Media delivery"),
          kind: "select",
          help: deliveryHelp(kind, service),
          options: [
            ...(unset === SERVER ? [{ value: SERVER, label: t("Like the server") }] : []),
            { value: "relay", label: t("Relay through Ether") },
            { value: "auto", label: t("Auto") },
            { value: "redirect", label: t("Redirect to the source") },
          ],
        }}
        value={server.mediaDeliveryProviders?.[kind] ?? unset}
        path="server.mediaDeliveryProviders"
        disabled={saving}
        onChange={(value) => void choose(String(value))}
      />
      {error ? <MutationError error={error} /> : null}
    </div>
  );
}
