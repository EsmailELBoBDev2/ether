import { Button, Select, SettingsSection } from "@braedonsaunders/appkit-ui";
import { ArrowDown, ArrowUp, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { ErrorPanel } from "../../../components/feedback";
import { t } from "../../../i18n";
import { apiFetch } from "../../../lib/api";
import { useAsync } from "../../../lib/hooks";

type Group = { group: string; viewerId: number; roleId?: number };
type Provider = { pluginId: string; createViewers: boolean; groups: Group[] };
type Choice<T> = { id: T; name: string };

interface AccessSettings {
  plugins: Choice<string>[];
  viewers: Choice<number>[];
  roles: Choice<number>[];
  providers: Provider[] | null;
  locked: boolean;
}

const endpoint = "/viewers/sign-in-providers";

export function useSignInProviders(enabled: boolean) {
  return useAsync(
    (signal) => (enabled ? apiFetch<AccessSettings>(endpoint, { signal }) : Promise.resolve(null)),
    [enabled],
  );
}

export function SignInProviders({ settings }: { settings: ReturnType<typeof useSignInProviders> }) {
  const [selection, setSelection] = useState("");
  const [draft, setDraft] = useState<Provider[]>();
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>();
  if (settings.error) return <ErrorPanel error={settings.error} />;
  if (!settings.data) return null;

  const { plugins, viewers, roles, locked } = settings.data;
  const providers = draft ?? settings.data.providers ?? [];
  const choices = [
    ...plugins,
    ...providers
      .filter((provider) => !plugins.some((plugin) => plugin.id === provider.pluginId))
      .map((provider) => ({ id: provider.pluginId, name: provider.pluginId })),
  ];
  const pluginId = selection || choices[0]?.id;
  const provider = providers.find((item) => item.pluginId === pluginId);

  const update = (next: Provider | undefined) => {
    const updated = providers.filter((item) => item.pluginId !== pluginId);
    setDraft(next ? [...updated, next] : updated);
  };
  const groups = provider?.groups ?? [];
  const setGroups = (next: Group[]) => provider && update({ ...provider, groups: next });
  const changeGroup = (index: number, patch: Partial<Group>) =>
    setGroups(groups.map((group, i) => (i === index ? { ...group, ...patch } : group)));
  const moveGroup = (index: number, to: number) => {
    const reordered = [...groups];
    [reordered[index], reordered[to]] = [reordered[to]!, reordered[index]!];
    setGroups(reordered);
  };
  const save = async () => {
    setSaving(true);
    setError(undefined);
    try {
      await apiFetch(endpoint, { method: "PUT", body: JSON.stringify(providers) });
      await settings.reload();
      setDraft(undefined);
    } catch (err) {
      setError(err);
    } finally {
      setSaving(false);
    }
  };

  return (
    <SettingsSection title={t("Sign-in providers")}>
      {choices.length === 0 ? (
        <p>{t("Install a sign-in plugin to let viewers use their existing accounts.")}</p>
      ) : (
        <>
          {locked && <p>{t("The server configuration controls these settings.")}</p>}
          <fieldset disabled={locked || saving} className="provider-access">
            <label>
              {t("Sign-in provider")}
              <Select
                sheetTitle={t("Sign-in provider")}
                aria-label={t("Sign-in provider")}
                disabled={locked || saving}
                value={pluginId}
                onChange={(event) => setSelection(event.target.value)}
              >
                {choices.map(({ id, name }) => (
                  <option key={id} value={id}>
                    {name}
                  </option>
                ))}
              </Select>
            </label>
            <label className="provider-access-check">
              <input
                type="checkbox"
                checked={!!provider}
                onChange={(event) =>
                  update(
                    event.target.checked && pluginId
                      ? { pluginId, createViewers: false, groups: [] }
                      : undefined,
                  )
                }
              />
              {t("Allow sign-in")}
            </label>
            {provider && (
              <>
                <label className="provider-access-check">
                  <input
                    type="checkbox"
                    checked={provider.createViewers}
                    onChange={(event) =>
                      update({ ...provider, createViewers: event.target.checked })
                    }
                  />
                  {t("Create viewers on first sign-in")}
                </label>
                <p>{t("The first matching group in this list sets access.")}</p>
                <ol className="provider-access-list">
                  {groups.map((group, index) => (
                    <li key={index}>
                      <label>
                        {t("Group name or ID")}
                        <input
                          value={group.group}
                          onChange={(event) => changeGroup(index, { group: event.target.value })}
                        />
                      </label>
                      <label>
                        {t("Copy access from")}
                        <Select
                          sheetTitle={t("Copy access from")}
                          aria-label={t("Copy access from")}
                          disabled={locked || saving}
                          value={group.viewerId}
                          onChange={(event) =>
                            changeGroup(index, { viewerId: Number(event.target.value) })
                          }
                        >
                          <option value={0}>{t("Choose a viewer")}</option>
                          {viewers.map(({ id, name }) => (
                            <option key={id} value={id}>
                              {name}
                            </option>
                          ))}
                        </Select>
                      </label>
                      <label>
                        {t("Console role")}
                        <Select
                          sheetTitle={t("Console role")}
                          aria-label={t("Console role")}
                          disabled={locked || saving}
                          value={group.roleId ?? 0}
                          onChange={(event) =>
                            changeGroup(index, { roleId: Number(event.target.value) })
                          }
                        >
                          <option value={0}>{t("No console access")}</option>
                          {roles.map(({ id, name }) => (
                            <option key={id} value={id}>
                              {name}
                            </option>
                          ))}
                        </Select>
                      </label>
                      <div className="provider-access-actions">
                        <Button
                          size="sm"
                          variant="ghost"
                          aria-label={t("Move up")}
                          disabled={index === 0}
                          onClick={() => moveGroup(index, index - 1)}
                        >
                          <ArrowUp size={16} />
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          aria-label={t("Move down")}
                          disabled={index === groups.length - 1}
                          onClick={() => moveGroup(index, index + 1)}
                        >
                          <ArrowDown size={16} />
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          aria-label={t("Remove group")}
                          onClick={() => setGroups(groups.filter((_, i) => i !== index))}
                        >
                          <Trash2 size={16} />
                        </Button>
                      </div>
                    </li>
                  ))}
                </ol>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => setGroups([...groups, { group: "", viewerId: 0 }])}
                >
                  <Plus size={16} /> {t("Add group")}
                </Button>
              </>
            )}
            <div>
              <Button disabled={!draft || saving} onClick={() => void save()}>
                {t("Save")}
              </Button>
            </div>
          </fieldset>
          {error != null && <ErrorPanel error={error} />}
        </>
      )}
    </SettingsSection>
  );
}
