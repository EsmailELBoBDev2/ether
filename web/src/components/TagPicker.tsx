import { Badge, Input } from "@braedonsaunders/appkit-ui";
import { X } from "lucide-react";
import { useId, useState } from "react";
import { t } from "../i18n";
import { apiFetch } from "../lib/api";
import { useAsync } from "../lib/hooks";

/** One owner tag in use and how many titles carry it. */
export type OwnerTag = { tag: string; count: number };

/** Every owner tag in use, most used first. */
export function useOwnerTags(enabled = true) {
  return useAsync(
    (signal) =>
      enabled
        ? apiFetch<{ tags: OwnerTag[] }>("/catalog/tags", { signal }).then((r) => r.tags)
        : Promise.resolve([]),
    [enabled],
  );
}

export function normalizeTag(text: string): string {
  const tag = text.trim().toLowerCase();
  return [...tag].length <= 64 && !tag.includes("\0") ? tag : "";
}

/** Owner tags as removable chips, with suggestions from the tags in use. */
export function TagPicker({
  value,
  onChange,
  ariaLabel,
}: {
  value: string[];
  onChange: (tags: string[]) => void;
  ariaLabel: string;
}) {
  const listId = useId();
  const { data: suggestions } = useOwnerTags();
  const [draft, setDraft] = useState("");
  const add = (text: string) => {
    const tag = normalizeTag(text);
    if (tag && !value.includes(tag) && value.length < 100) onChange([...value, tag]);
    setDraft("");
  };
  return (
    <div className="flex flex-col gap-2">
      {value.length ? (
        <div className="flex flex-wrap gap-1.5">
          {value.map((tag) => (
            <Badge key={tag} variant="secondary" className="gap-1">
              {tag}
              <button
                type="button"
                className="rounded-sm text-fg-muted hover:text-fg"
                aria-label={t("Remove {tag}", { tag })}
                onClick={() => onChange(value.filter((v) => v !== tag))}
              >
                <X size={12} aria-hidden />
              </button>
            </Badge>
          ))}
        </div>
      ) : null}
      <Input
        list={listId}
        aria-label={ariaLabel}
        value={draft}
        disabled={value.length >= 100}
        placeholder={t("Type a tag and press Enter")}
        onChange={(event) => setDraft(event.currentTarget.value)}
        onKeyDown={(event) => {
          if (event.key !== "Enter") return;
          event.preventDefault();
          add(draft);
        }}
        onBlur={() => {
          if (draft.trim()) add(draft);
        }}
      />
      <datalist id={listId}>
        {(suggestions ?? [])
          .filter((s) => !value.includes(s.tag))
          .map((s) => (
            <option key={s.tag} value={s.tag} />
          ))}
      </datalist>
    </div>
  );
}
