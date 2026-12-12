import { DashboardPanel } from "@braedonsaunders/appkit-dashboard/primitives";
import { Button } from "@braedonsaunders/appkit-ui";
import { Contact } from "lucide-react";
import { useState } from "react";
import { ContactLinks } from "../../components/ContactLinks";
import { ViewerContactForm } from "../../components/ViewerContactForm";
import { Drawer } from "../../components/Drawer";
import { LoadingRows } from "../../components/feedback";
import { t } from "../../i18n";
import { apiFetch } from "../../lib/api";
import { hasContact, parseViewerContact } from "../../lib/contact";
import { useAsync } from "../../lib/hooks";

export function ViewerContactCard({ viewerId }: { viewerId: number }) {
  const path = `/viewers/${viewerId}/contact-info`;
  const state = useAsync(
    async (signal) => parseViewerContact(await apiFetch(path, { signal })),
    [path],
  );
  const [editing, setEditing] = useState(false);
  return (
    <DashboardPanel title={t("Contact")} icon={<Contact size={16} />}>
      {state.loading ? (
        <LoadingRows rows={2} />
      ) : state.error || !state.data ? (
        <div className="space-y-2">
          <p role="alert" className="text-sm text-danger">
            {t("The request could not be completed. Try again.")}
          </p>
          <Button variant="secondary" onClick={() => void state.reload()}>
            {t("Try again")}
          </Button>
        </div>
      ) : (
        <div className="space-y-3">
          {hasContact(state.data) ? (
            <ContactLinks contact={state.data} />
          ) : (
            <p className="text-sm text-fg-muted">{t("No contact info yet.")}</p>
          )}
          <Button variant="secondary" onClick={() => setEditing(true)}>
            {t("Edit")}
          </Button>
          {editing ? (
            <Drawer open onClose={() => setEditing(false)} title={t("Edit viewer contact info")}>
              <ViewerContactForm
                initial={state.data}
                save={async (value) =>
                  parseViewerContact(
                    await apiFetch(path, { method: "PUT", body: JSON.stringify(value) }),
                  )
                }
                onSaved={(value) => {
                  state.setData(value);
                  setEditing(false);
                }}
                onCancel={() => setEditing(false)}
              />
            </Drawer>
          ) : null}
        </div>
      )}
    </DashboardPanel>
  );
}
