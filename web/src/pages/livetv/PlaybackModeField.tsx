import { Select } from "@braedonsaunders/appkit-ui";
import { useId } from "react";
import { Field } from "../../components/fields";
import { t } from "../../i18n";
import type { PlaybackMode } from "./model";

type Props =
  | { value: PlaybackMode; inherited?: never; onChange: (mode: PlaybackMode) => void }
  | {
      value: PlaybackMode | "";
      inherited: PlaybackMode;
      onChange: (mode: PlaybackMode | "") => void;
    };

export function PlaybackModeField(props: Props) {
  const id = useId();
  const automatic = t("Automatic");
  const copyFirst = t("Copy-first");
  return (
    <Field
      label={t("Playback mode")}
      htmlFor={id}
      hint={
        <>
          {t(
            "Copy-first uses less processing and shares one connection per channel. An unreliable stream may pause or cut out.",
          )}{" "}
          {t("Forced conversion, channel looks, and Rock solid take priority.")}
        </>
      }
    >
      <Select
        id={id}
        value={props.value}
        onChange={(e) => {
          const value = e.currentTarget.value;
          if (value === "automatic" || value === "copy-first") props.onChange(value);
          else if (props.inherited !== undefined) props.onChange("");
        }}
      >
        {props.inherited !== undefined ? (
          <option value="">
            {t("Use source setting ({mode})", {
              mode: props.inherited === "copy-first" ? copyFirst : automatic,
            })}
          </option>
        ) : null}
        <option value="automatic">{automatic}</option>
        <option value="copy-first">{copyFirst}</option>
      </Select>
    </Field>
  );
}
