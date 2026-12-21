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
  TOP_SHADE_DEFAULT,
  withLayerSection,
  type DesignFont,
  type DesignLayers,
  type LogoBox,
  type Shade,
} from "../designLayers";

/**
 * Inspector controls for the exact layer model. Each section starts on
 * "Automatic" (absent) and the owner opts in, so existing designs keep their
 * look until someone edits them. Imported PostersPlus designs land here too.
 */

const pct = (v: number) => Math.round(v * 1000) / 10;
const frac = (v: number) => Math.round(v * 10) / 1000;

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
  const id = useId();
  const fonts = useAsync(
    async (signal) =>
      (await apiFetch<{ fonts?: DesignFont[] | null }>("/discovery/overlays/fonts", { signal }))
        .fonts ?? [],
    [],
  );
  const current = layers?.font ?? "";
  const options = [
    { value: "", label: t("Automatic") },
    ...(fonts.data ?? []).map((f) => ({
      value: f.id,
      label: f.label,
      hint: f.licence || undefined,
    })),
  ];
  if (current && !options.some((o) => o.value === current))
    options.push({ value: current, label: current, hint: t("Not installed") });
  return (
    <div className="space-y-1">
      <label htmlFor={id} className="block text-[11px] text-fg-muted">
        {t("Label font")}
      </label>
      <SearchSelect
        id={id}
        ariaLabel={t("Label font")}
        value={current}
        disabled={disabled}
        options={options}
        onChange={(font) => onChange(withLayerSection(layers, "font", font || undefined))}
        {...searchSelectLabels()}
      />
    </div>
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

/** Top and bottom bands on the vignette layer. */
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
