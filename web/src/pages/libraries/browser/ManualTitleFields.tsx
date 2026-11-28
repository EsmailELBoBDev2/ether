import { Button, Input, Select, Textarea } from "@braedonsaunders/appkit-ui";
import { useId } from "react";
import { LockKeyhole } from "lucide-react";
import { t } from "../../../i18n";

export type Fields = {
  title: string;
  originalTitle: string;
  year: number;
  releaseDate: string;
  summary: string;
  runtimeMinutes: number;
  language: string;
  genres: string[];
  contentRating: string;
  searchTerms: string;
};

export const initialFields: Fields = {
  title: "",
  originalTitle: "",
  year: 0,
  releaseDate: "",
  summary: "",
  runtimeMinutes: 0,
  language: "",
  genres: [],
  contentRating: "",
  searchTerms: "",
};

export function fieldLabels() {
  return {
    title: t("Title"),
    originalTitle: t("Original title"),
    year: t("Year"),
    releaseDate: t("Release date"),
    summary: t("Overview"),
    runtimeMinutes: t("Runtime (minutes)"),
    language: t("Language"),
    genres: t("Genres"),
    contentRating: t("Content rating"),
    searchTerms: t("Search terms"),
  };
}

export function ManualTitleFields({
  fields,
  onChange,
  locked = [],
  onReset,
  disabled,
  showSearch,
}: {
  fields: Fields;
  onChange: (key: keyof Fields, value: Fields[keyof Fields]) => void;
  locked?: string[];
  onReset?: (key: keyof Fields) => void;
  disabled?: boolean;
  showSearch?: boolean;
}) {
  const labels = fieldLabels();
  const id = useId();
  const change = (key: keyof Fields, value: string) => {
    if (key === "year" || key === "runtimeMinutes") {
      onChange(key, Number(value));
    } else if (key === "genres") {
      onChange(key, value.split(","));
    } else {
      onChange(key, value);
    }
  };

  return (
    <fieldset disabled={disabled} className="grid gap-x-4 gap-y-3 sm:grid-cols-2">
      {(Object.keys(labels) as (keyof Fields)[])
        .filter((key) => key !== "searchTerms" || showSearch)
        .map((key) => {
          const value = fields[key];
          const isLocked = locked.includes(key);
          const wide =
            key === "title" || key === "summary" || key === "genres" || key === "searchTerms";
          return (
            <div key={key} className={wide ? "min-w-0 sm:col-span-2" : "min-w-0"}>
              <div className="flex items-center justify-between gap-2">
                <label
                  className="flex min-h-8 items-center gap-1.5 text-sm font-medium"
                  htmlFor={`${id}-${key}`}
                >
                  {labels[key]}
                  {isLocked ? <LockKeyhole size={14} aria-label={t("Locked")} /> : null}
                </label>
                {isLocked && onReset ? (
                  <Button type="button" size="sm" variant="ghost" onClick={() => onReset(key)}>
                    {t("Reset to source")}
                  </Button>
                ) : null}
              </div>
              {key === "summary" ? (
                <Textarea
                  id={`${id}-${key}`}
                  rows={4}
                  maxLength={16000}
                  value={String(value)}
                  onChange={(event) => change(key, event.target.value)}
                />
              ) : (
                <Input
                  id={`${id}-${key}`}
                  className="w-full"
                  required={key === "title"}
                  type={
                    key === "releaseDate" ? "date" : typeof value === "number" ? "number" : "text"
                  }
                  min={key === "year" ? 1800 : typeof value === "number" ? 0 : undefined}
                  max={key === "year" ? 2200 : key === "runtimeMinutes" ? 14400 : undefined}
                  maxLength={
                    key === "language"
                      ? 35
                      : key === "contentRating"
                        ? 64
                        : key === "genres"
                          ? undefined
                          : 300
                  }
                  placeholder={key === "genres" ? t("Separate with commas") : undefined}
                  value={Array.isArray(value) ? value.join(",") : value || ""}
                  onChange={(event) => change(key, event.target.value)}
                />
              )}
            </div>
          );
        })}
    </fieldset>
  );
}

export function ManualVideoType({
  value,
  onChange,
}: {
  value: string;
  onChange: (value: "movie" | "other") => void;
}) {
  return (
    <label className="grid gap-1 text-sm font-medium">
      {t("Type")}
      <Select
        value={value}
        searchable={false}
        onChange={(event) => onChange(event.target.value === "other" ? "other" : "movie")}
      >
        <option value="movie">{t("Movie")}</option>
        <option value="other">{t("Other video")}</option>
      </Select>
    </label>
  );
}
