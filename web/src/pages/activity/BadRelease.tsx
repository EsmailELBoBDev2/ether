import { Button, toast } from "@braedonsaunders/appkit-ui";
import { Ban } from "lucide-react";
import { useState } from "react";
import { t } from "../../i18n";
import { releaseConsole } from "../../lib/releases";

export function BadRelease({
  titleKey,
  releaseId,
  releaseName,
}: {
  titleKey: string;
  releaseId: string;
  releaseName?: string;
}) {
  const [busy, setBusy] = useState(false);

  async function block() {
    setBusy(true);
    try {
      await releaseConsole.setTitleBlock(titleKey, { releaseId, name: releaseName, blocked: true });
      toast.success(t("Release blocked"));
    } catch {
      toast.error(t("That didn't work"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Button
      size="sm"
      variant="outline"
      className="whitespace-nowrap"
      disabled={busy}
      onClick={(event) => {
        event.stopPropagation();
        void block();
      }}
    >
      <Ban size={14} aria-hidden /> {t("Bad release")}
    </Button>
  );
}
