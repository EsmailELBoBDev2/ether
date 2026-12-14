import { Button, Input, Label, toast } from "@braedonsaunders/appkit-ui";
import { UserRound } from "lucide-react";
import { useId, useState } from "react";
import { ConsoleAvatar } from "../../components/ConsoleImage";
import { Drawer } from "../../components/Drawer";
import { localized, t } from "../../i18n";
import { apiFetch } from "../../lib/api";

const avatars = localized(() => [
  { value: "blue", label: t("Blue"), color: "bg-[#3765c3]" },
  { value: "green", label: t("Green"), color: "bg-[#287f5e]" },
  { value: "purple", label: t("Purple"), color: "bg-[#7d4eb1]" },
  { value: "orange", label: t("Orange"), color: "bg-[#b35d31]" },
]);

export function ProfileEditor({
  name,
  photo,
  path,
  token,
  onClose,
  onSaved,
}: {
  name: string;
  photo?: string;
  path: string;
  token?: string;
  onClose: () => void;
  onSaved: (name: string) => void;
}) {
  const nameId = useId();
  const photoId = useId();
  const formId = useId();
  const [draft, setDraft] = useState(name);
  const [picked, setPicked] = useState("");
  const [uploaded, setUploaded] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const preview = avatars.find((a) => a.value === picked);
  return (
    <Drawer
      open
      title={t("Edit profile")}
      onClose={onClose}
      size="md"
      footer={
        <div className="flex justify-end gap-2">
          <Button variant="outline" onClick={onClose}>
            {t("Cancel")}
          </Button>
          <Button form={formId} type="submit" disabled={busy || !draft.trim()}>
            {t("Save")}
          </Button>
        </div>
      }
    >
      <form
        id={formId}
        className="space-y-5"
        onSubmit={async (event) => {
          event.preventDefault();
          setBusy(true);
          setError("");
          try {
            const body = JSON.stringify({
              name: draft.trim(),
              ...(picked
                ? { avatar: picked }
                : uploaded !== undefined
                  ? { photo: uploaded.split(",").at(-1) }
                  : {}),
            });
            let result: { name: string };
            if (token) {
              const response = await fetch(`/ether/api${path}`, {
                method: "PUT",
                headers: {
                  Authorization: `Bearer ${token}`,
                  "Content-Type": "application/json",
                  "X-Ether-Request": "1",
                },
                body,
              });
              if (!response.ok) throw new Error(String(response.status));
              result = (await response.json()) as { name: string };
            } else {
              result = await apiFetch<{ name: string }>(path, { method: "PUT", body });
            }
            onSaved(result.name);
            toast.success(t("Profile saved"));
            onClose();
          } catch {
            setError(t("Could not save the profile. Check the name and photo."));
          } finally {
            setBusy(false);
          }
        }}
      >
        <div className="space-y-2">
          <Label htmlFor={nameId}>{t("Display name")}</Label>
          <Input
            id={nameId}
            value={draft}
            maxLength={80}
            onChange={(e) => setDraft(e.target.value)}
            autoFocus
          />
        </div>
        <div className="space-y-3">
          <Label htmlFor={photoId}>{t("Profile photo")}</Label>
          <div>
            {preview ? (
              <span
                className={`grid size-16 place-items-center rounded-full text-white ${preview.color}`}
              >
                <UserRound size={32} />
              </span>
            ) : (
              <ConsoleAvatar
                name={draft}
                src={uploaded === undefined ? photo : uploaded}
                className="size-16"
              />
            )}
          </div>
          <Input
            id={photoId}
            type="file"
            aria-label={t("Upload photo")}
            accept="image/png,image/jpeg,image/gif,image/webp"
            onChange={(e) => {
              const file = e.target.files?.[0];
              if (!file) return;
              if (file.size > 5 * 1024 * 1024) {
                setError(t("Choose an image under 5 MB."));
                return;
              }
              const reader = new FileReader();
              reader.onload = () => {
                setPicked("");
                setError("");
                setUploaded(String(reader.result));
              };
              reader.readAsDataURL(file);
            }}
          />
          <div className="flex flex-wrap items-center gap-2">
            {avatars.map((avatar) => (
              <Button
                key={avatar.value}
                variant="outline"
                type="button"
                aria-pressed={picked === avatar.value}
                onClick={() => {
                  setUploaded(undefined);
                  setPicked(avatar.value);
                }}
              >
                <span className={`size-3 rounded-full ${avatar.color}`} />
                {avatar.label}
              </Button>
            ))}
            {(photo || uploaded || picked) && (
              <Button
                variant="ghost"
                type="button"
                onClick={() => {
                  setUploaded("");
                  setPicked("");
                }}
              >
                {t("Remove photo")}
              </Button>
            )}
          </div>
        </div>
        {error && (
          <p role="alert" className="text-sm text-danger">
            {error}
          </p>
        )}
      </form>
    </Drawer>
  );
}
