import { SearchSelect, Switch } from "@braedonsaunders/appkit-ui";
import { useId } from "react";
import { ScrubNumber } from "../../../components/studio";
import { t } from "../../../i18n";
import { searchSelectLabels } from "../../../i18n/appkit-labels";
import { apiFetch } from "../../../lib/api";
import { useAsync } from "../../../lib/hooks";
import {
  BOTTOM_SHADE_DEFAULT,
  LOGO_BOX_DEFAULT,
  TITLE_TEXT_DEFAULT,
  TITLE_TEXT_LIMITS,
  TOP_SHADE_DEFAULT,
  withLayerSection,
  type DesignFont,
  type DesignLayers,
  type LogoBox,
  type Shade,
  type TitleText,
} from "../designLayers";

/**
 * Inspector controls for the exact layer model. Each section starts on
 * "Automatic" (absent) and the owner opts in, so existing designs keep their
 * look until someone edits them. Imported PostersPlus designs land here too.
 */

const pct = (v: number) => Math.round(v * 1000) / 10;
const frac = (v: number) => Math.round(v * 10) / 1000;
const TITLE_ONLY_FONTS: DesignFont[] = [
  { id: "bebasneue", label: "Bebas Neue", licence: "OFL-1.1" },
  { id: "anton", label: "Anton", licence: "OFL-1.1" },
];

/** A labelled switch. appkit's Switch renders its own <label>, so never wrap it in one. */
export function LayerSwitch({
  label,
  checked,
  disabled,
  strong,
  onChange,
}: {
  label: string;
  checked: boolean;
  disabled?: boolean;
  strong?: boolean;
  onChange: (on: boolean) => void;
}) {
  const id = useId();
  return (
    <div className="col-span-full flex items-center justify-between gap-3">
      <label
        htmlFor={id}
        className={`cursor-pointer text-xs text-fg${strong ? " font-medium" : ""}`}
      >
        {label}
      </label>
      <Switch
        id={id}
        aria-label={label}
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.currentTarget.checked)}
      />
    </div>
  );
}

const ToggleHeader = (props: Omit<Parameters<typeof LayerSwitch>[0], "strong">) => (
  <LayerSwitch strong {...props} />
);

function Segmented<T extends string>({
  label,
  value,
  options,
  disabled,
  onChange,
}: {
  label: string;
  value: T;
  options: { value: T; label: string }[];
  disabled?: boolean;
  onChange: (v: T) => void;
}) {
  return (
    <div className="space-y-1">
      <p className="text-[11px] text-fg-muted">{label}</p>
      <div className="metadata-view-switch w-full" role="group" aria-label={label}>
        {options.map((o) => (
          <button
            key={o.value}
            type="button"
            className="flex-1 justify-center"
            aria-pressed={value === o.value}
            disabled={disabled}
            onClick={() => onChange(o.value)}
          >
            {o.label}
          </button>
        ))}
      </div>
    </div>
  );
}

/** Label font for every text the builtin layers draw. */
export function LayerFontControl({
  layers,
  disabled,
  onChange,
}: {
  layers: DesignLayers | undefined;
  disabled?: boolean;
  onChange: (layers: DesignLayers | undefined) => void;
}) {
  return (
    <DesignFontPicker
      label={t("Label font")}
      value={layers?.font ?? ""}
      automatic
      disabled={disabled}
      onChange={(font) => onChange(withLayerSection(layers, "font", font || undefined))}
    />
  );
}

function DesignFontPicker({
  label,
  value,
  automatic,
  allowTitleFonts,
  disabled,
  onChange,
}: {
  label: string;
  value: string;
  automatic?: boolean;
  allowTitleFonts?: boolean;
  disabled?: boolean;
  onChange: (font: string) => void;
}) {
  const id = useId();
  const fonts = useAsync(
    async (signal) =>
      (await apiFetch<{ fonts?: DesignFont[] | null }>("/discovery/overlays/fonts", { signal }))
        .fonts ?? [],
    [],
  );
  const choices = (fonts.data ?? []).filter(
    (font) => allowTitleFonts || !TITLE_ONLY_FONTS.some((titleFont) => titleFont.id === font.id),
  );
  if (allowTitleFonts) {
    choices.push(
      ...TITLE_ONLY_FONTS.filter((font) => !choices.some((choice) => choice.id === font.id)),
    );
  }
  const options = [
    ...(automatic ? [{ value: "", label: t("Automatic") }] : []),
    ...choices.map((f) => ({
      value: f.id,
      label: f.label,
      hint: f.licence || undefined,
    })),
  ];
  if (value && !options.some((o) => o.value === value))
    options.push({ value, label: value, hint: fonts.loading ? undefined : t("Not installed") });
  return (
    <div className="space-y-1">
      <label htmlFor={id} className="block text-[11px] text-fg-muted">
        {label}
      </label>
      <SearchSelect
        id={id}
        ariaLabel={label}
        triggerClassName="h-8 min-h-0"
        value={value}
        disabled={disabled}
        options={options}
        onChange={onChange}
        {...searchSelectLabels()}
      />
    </div>
  );
}

export function TitleTextControls({
  layers,
  disabled,
  onChange,
}: {
  layers: DesignLayers | undefined;
  disabled?: boolean;
  onChange: (layers: DesignLayers | undefined) => void;
}) {
  const enabled = layers?.titleText !== undefined;
  const title = { ...TITLE_TEXT_DEFAULT, ...layers?.titleText };
  const sectionLabel = t("Title when a logo is unavailable");
  const set = (patch: TitleText) =>
    onChange(withLayerSection(layers, "titleText", { ...title, ...patch }));
  const fractions = [
    { key: "size", label: t("Size") },
    { key: "lineHeight", label: t("Line height") },
    { key: "bottom", label: t("Bottom") },
    { key: "shadow", label: t("Shadow offset") },
  ] as const;
  return (
    <fieldset aria-label={sectionLabel} className="min-w-0 space-y-2.5">
      <ToggleHeader
        label={sectionLabel}
        checked={enabled}
        disabled={disabled}
        onChange={(on) =>
          onChange(withLayerSection(layers, "titleText", on ? TITLE_TEXT_DEFAULT : undefined))
        }
      />
      {enabled ? (
        <>
          <DesignFontPicker
            label={t("Font")}
            value={title.font}
            allowTitleFonts
            disabled={disabled}
            onChange={(font) => set({ font })}
          />
          <LayerSwitch
            label={t("Uppercase")}
            checked={title.uppercase}
            disabled={disabled}
            onChange={(uppercase) => set({ uppercase })}
          />
          <div className="grid grid-cols-2 gap-2">
            <ScrubNumber
              label={t("Max lines")}
              value={title.maxLines}
              min={TITLE_TEXT_LIMITS.maxLines[0]}
              max={TITLE_TEXT_LIMITS.maxLines[1]}
              disabled={disabled}
              onChange={(maxLines) => set({ maxLines: Math.round(maxLines) })}
            />
            {fractions.map(({ key, label }) => (
              <ScrubNumber
                key={key}
                label={label}
                value={title[key] * 100}
                min={pct(TITLE_TEXT_LIMITS[key][0])}
                max={pct(TITLE_TEXT_LIMITS[key][1])}
                step={0.01}
                unit="%"
                disabled={disabled}
                onChange={(v) => set({ [key]: Math.round(v * 100) / 10000 })}
              />
            ))}
          </div>
        </>
      ) : null}
    </fieldset>
  );
}

/** Logo box on the logo layer: the clearlogo fits inside, centred across. */
export function LogoBoxControls({
  layers,
  disabled,
  onChange,
}: {
  layers: DesignLayers | undefined;
  disabled?: boolean;
  onChange: (layers: DesignLayers | undefined) => void;
}) {
  const box = layers?.logo;
  const set = (patch: Partial<LogoBox>) =>
    onChange(withLayerSection(layers, "logo", { ...(box ?? LOGO_BOX_DEFAULT), ...patch }));
  return (
    <div className="space-y-2.5">
      <ToggleHeader
        label={t("Exact logo box")}
        checked={Boolean(box)}
        disabled={disabled}
        onChange={(on) =>
          onChange(withLayerSection(layers, "logo", on ? { ...LOGO_BOX_DEFAULT } : undefined))
        }
      />
      {box ? (
        <>
          <div className="grid grid-cols-2 gap-2">
            <ScrubNumber
              label={t("Max W")}
              ariaLabel={t("Logo maximum width")}
              value={pct(box.maxWidth)}
              min={5}
              max={150}
              step={0.5}
              unit="%"
              disabled={disabled}
              onChange={(v) => set({ maxWidth: frac(v) })}
            />
            <ScrubNumber
              label={t("Max H")}
              ariaLabel={t("Logo maximum height")}
              value={pct(box.maxHeight)}
              min={2}
              max={100}
              step={0.5}
              unit="%"
              disabled={disabled}
              onChange={(v) => set({ maxHeight: frac(v) })}
            />
            <ScrubNumber
              label={t("Bottom")}
              ariaLabel={t("Logo line from the bottom")}
              value={pct(box.bottom)}
              min={0}
              max={100}
              step={0.5}
              unit="%"
              disabled={disabled}
              onChange={(v) => set({ bottom: frac(v) })}
            />
            {box.anchor === "center" ? (
              <ScrubNumber
                label={t("Box H")}
                ariaLabel={t("Logo centring box height")}
                value={pct(box.capHeight)}
                min={2}
                max={100}
                step={0.5}
                unit="%"
                disabled={disabled}
                onChange={(v) => set({ capHeight: frac(v) })}
              />
            ) : null}
          </div>
          <Segmented<LogoBox["anchor"]>
            label={t("Logo sits")}
            value={box.anchor}
            disabled={disabled}
            options={[
              { value: "center", label: t("Centred in box") },
              { value: "bottom", label: t("On the line") },
            ]}
            onChange={(anchor) => set({ anchor })}
          />
          <Segmented<NonNullable<LogoBox["shadow"]> | "">
            label={t("Shadow")}
            value={box.shadow ?? ""}
            disabled={disabled}
            options={[
              { value: "", label: t("None") },
              { value: "soft", label: t("Soft") },
              { value: "strong", label: t("Strong") },
              { value: "wide", label: t("Wide") },
            ]}
            onChange={(shadow) => set({ shadow: shadow || undefined })}
          />
        </>
      ) : null}
    </div>
  );
}

function ShadeControls({
  label,
  shade,
  fallback,
  disabled,
  onChange,
}: {
  label: string;
  shade: Shade | undefined;
  fallback: Shade;
  disabled?: boolean;
  onChange: (shade: Shade | undefined) => void;
}) {
  const set = (patch: Partial<Shade>) => onChange({ ...(shade ?? fallback), ...patch });
  return (
    <div className="space-y-2.5">
      <ToggleHeader
        label={label}
        checked={Boolean(shade)}
        disabled={disabled}
        onChange={(on) => onChange(on ? { ...fallback } : undefined)}
      />
      {shade ? (
        <>
          <div className="grid grid-cols-3 gap-2">
            <ScrubNumber
              label={t("Height")}
              ariaLabel={t("{shade} height", { shade: label })}
              value={pct(shade.height)}
              min={0}
              max={100}
              step={0.5}
              unit="%"
              disabled={disabled}
              onChange={(v) => set({ height: frac(v) })}
            />
            <ScrubNumber
              label={t("Edge")}
              ariaLabel={t("{shade} opacity at the edge", { shade: label })}
              value={Math.round(shade.opacity * 100)}
              min={0}
              max={100}
              step={1}
              unit="%"
              disabled={disabled}
              onChange={(v) => set({ opacity: v / 100 })}
            />
            <ScrubNumber
              label={t("Curve")}
              ariaLabel={t("{shade} curve", { shade: label })}
              value={shade.curve}
              min={0.2}
              max={4}
              step={0.05}
              disabled={disabled || shade.fade === "smooth"}
              onChange={(v) => set({ curve: Math.round(v * 100) / 100 })}
            />
          </div>
          <div className="grid grid-cols-2 gap-2">
            <LayerSwitch
              label={t("Smooth fade")}
              checked={shade.fade === "smooth"}
              disabled={disabled}
              onChange={(on) => set({ fade: on ? "smooth" : undefined })}
            />
            <ScrubNumber
              label={t("Frost")}
              ariaLabel={t("{shade} frost", { shade: label })}
              value={pct(shade.frost ?? 0)}
              min={0}
              max={100}
              step={1}
              unit="%"
              disabled={disabled}
              onChange={(v) => set({ frost: frac(v) })}
            />
          </div>
          <Segmented<Shade["tint"]>
            label={t("Colour")}
            value={shade.tint}
            disabled={disabled}
            options={[
              { value: "", label: t("Black") },
              { value: "poster", label: t("From poster") },
            ]}
            onChange={(tint) => set({ tint })}
          />
          <LayerSwitch
            label={t("Only with a ribbon")}
            checked={Boolean(shade.withRibbon)}
            disabled={disabled}
            onChange={(on) => set({ withRibbon: on || undefined })}
          />
          <LayerSwitch
            label={t("Black shade with ribbon")}
            checked={Boolean(shade.plainWithRibbon)}
            disabled={disabled}
            onChange={(on) => set({ plainWithRibbon: on || undefined })}
          />
        </>
      ) : null}
    </div>
  );
}

/** Shade options on the vignette layer. */
export function ShadeBandControls({
  layers,
  disabled,
  onChange,
}: {
  layers: DesignLayers | undefined;
  disabled?: boolean;
  onChange: (layers: DesignLayers | undefined) => void;
}) {
  return (
    <div className="space-y-4">
      <LayerSwitch
        label={t("Shade posters that already include their title")}
        checked={layers?.shadeOnOriginal === true}
        disabled={disabled}
        onChange={(on) => onChange(withLayerSection(layers, "shadeOnOriginal", on))}
      />
      <ShadeControls
        label={t("Top shade")}
        shade={layers?.topShade}
        fallback={TOP_SHADE_DEFAULT}
        disabled={disabled}
        onChange={(s) => onChange(withLayerSection(layers, "topShade", s))}
      />
      <ShadeControls
        label={t("Bottom shade")}
        shade={layers?.bottomShade}
        fallback={BOTTOM_SHADE_DEFAULT}
        disabled={disabled}
        onChange={(s) => onChange(withLayerSection(layers, "bottomShade", s))}
      />
    </div>
  );
}
