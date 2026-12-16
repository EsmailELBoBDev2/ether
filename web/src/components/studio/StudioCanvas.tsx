import { useEffect, useRef, type ReactNode } from "react";
import type { ResizeSide, StudioRect, StudioSelectionBox, StudioSnapGuides } from "./types";

const RESIZE_HANDLES: ReadonlyArray<readonly [ResizeSide, number, number]> = [
  ["nw", 0, 0],
  ["n", 0.5, 0],
  ["ne", 1, 0],
  ["e", 1, 0.5],
  ["se", 1, 1],
  ["s", 0.5, 1],
  ["sw", 0, 1],
  ["w", 0, 0.5],
];

function cursorForSide(side: ResizeSide): string {
  if (side === "n" || side === "s") return "cursor-ns-resize";
  if (side === "e" || side === "w") return "cursor-ew-resize";
  if (side === "nw" || side === "se") return "cursor-nwse-resize";
  return "cursor-nesw-resize";
}

function guideColor(kind: StudioSnapGuides["xKind"]): string {
  if (kind === "sibling") return "#38bdf8";
  if (kind === "canvas") return "#f472b6";
  return "#ff77d4";
}

export type StudioViewportProps = {
  /** Target aspect ratio (width / height), e.g. `16 / 9` or `2 / 3`. */
  aspectRatio: number;
  /** Fit the canvas inside the viewport bounds using a ResizeObserver. */
  fit?: boolean;
  /** Current zoom multiplier (metadata attribute; callers apply to stage width). */
  zoom?: number;
  /** Minimum computed fit width in CSS pixels. Defaults to 120. */
  minWidth?: number;
  className?: string;
  onFitWidth?(w: number): void;
  children: ReactNode;
};

/**
 * Dotted-grid studio stage viewport that measures available bounds and computes
 * an aspect-ratio-fitted width whenever `fit` is enabled.
 */
export function StudioViewport({
  aspectRatio,
  fit,
  zoom,
  minWidth = 120,
  className,
  onFitWidth,
  children,
}: StudioViewportProps) {
  const viewportRef = useRef<HTMLDivElement>(null);
  const onFitWidthRef = useRef(onFitWidth);
  onFitWidthRef.current = onFitWidth;

  useEffect(() => {
    if (!fit || !viewportRef.current) return;
    const observer = new ResizeObserver(([entry]) => {
      if (!entry) return;
      const fitted = Math.max(
        minWidth,
        Math.min(entry.contentRect.width, entry.contentRect.height * aspectRatio),
      );
      onFitWidthRef.current?.(fitted);
    });
    observer.observe(viewportRef.current);
    return () => observer.disconnect();
  }, [fit, aspectRatio, minWidth]);

  return (
    <div
      ref={viewportRef}
      data-zoom={zoom}
      className={
        className ??
        (fit
          ? "relative flex h-full min-h-0 items-center justify-center overflow-auto p-6"
          : "overflow-auto p-4")
      }
      style={{
        backgroundImage:
          "radial-gradient(color-mix(in srgb, var(--color-border, #ffffff12) 35%, transparent) 1px, transparent 1px)",
        backgroundSize: "12px 12px",
      }}
    >
      {children}
    </div>
  );
}

export type StudioSelectionOverlayProps = {
  width: number;
  height: number;
  screenUnit: number;
  touch?: boolean;
  safe?: boolean;
  safeInsets?: [number, number];
  hoverBox?: StudioSelectionBox;
  selectionBox?: StudioSelectionBox;
  rotatable?: boolean;
  marquee?: StudioRect;
  guides?: StudioSnapGuides;
  children?: ReactNode;
};

/**
 * Crisp vector overlay for studio canvases: safe-area guides, hover outline,
 * selection bounding box with 8 resize handles, optional rotation stem,
 * marquee rectangle, snap guide lines, and an arbitrary SVG children slot.
 */
export function StudioSelectionOverlay({
  width,
  height,
  screenUnit,
  touch,
  safe,
  safeInsets = [0.05, 0.1],
  hoverBox,
  selectionBox,
  rotatable,
  marquee,
  guides,
  children,
}: StudioSelectionOverlayProps) {
  const hoverDeg = hoverBox ? ((hoverBox.rotate ?? 0) * 180) / Math.PI : 0;
  const selectionDeg = selectionBox ? ((selectionBox.rotate ?? 0) * 180) / Math.PI : 0;
  const safeStrokeWidth = Math.max(1, screenUnit);
  const safeDash = `${6 * screenUnit} ${4 * screenUnit}`;
  const xGuideColor = guideColor(guides?.xKind);
  const yGuideColor = guideColor(guides?.yKind);
  const xLabelRightSide = guides?.x !== undefined && guides.x > width * 0.78;
  const yLabelBelow = guides?.y !== undefined && guides.y < height * 0.08;

  return (
    <svg
      viewBox={`0 0 ${width} ${height}`}
      className="pointer-events-none absolute inset-0 h-full w-full overflow-visible"
      aria-hidden="true"
    >
      {safe && (
        <g fill="none" stroke="#ffffff88" strokeWidth={safeStrokeWidth} strokeDasharray={safeDash}>
          {safeInsets.map((inset, index) => (
            <rect
              key={index}
              x={width * inset}
              y={height * inset}
              width={width * (1 - inset * 2)}
              height={height * (1 - inset * 2)}
            />
          ))}
        </g>
      )}
      {hoverBox && (
        <g
          transform={`translate(${hoverBox.x} ${hoverBox.y}) rotate(${hoverDeg})`}
          fill="none"
          stroke="#76a9ff"
          strokeWidth={screenUnit}
        >
          <rect width={hoverBox.w} height={hoverBox.h} />
        </g>
      )}
      {selectionBox && (
        <g
          transform={`translate(${selectionBox.x} ${selectionBox.y}) rotate(${selectionDeg})`}
          fill="none"
          stroke="#76a9ff"
          strokeWidth={screenUnit}
        >
          <rect width={selectionBox.w} height={selectionBox.h} />
          {RESIZE_HANDLES.map(([side, x, y]) => {
            const cx = x * selectionBox.w;
            const cy = y * selectionBox.h;
            const size = (touch ? 11 : 7) * screenUnit;
            const target = (touch ? 30 : 18) * screenUnit;
            return (
              <g key={side}>
                <rect
                  data-mode={`resize:${side}`}
                  className={`pointer-events-auto ${cursorForSide(side)}`}
                  x={cx - target / 2}
                  y={cy - target / 2}
                  width={target}
                  height={target}
                  fill="transparent"
                  stroke="none"
                />
                <rect
                  className="pointer-events-none"
                  x={cx - size / 2}
                  y={cy - size / 2}
                  width={size}
                  height={size}
                  fill="white"
                />
              </g>
            );
          })}
          {rotatable && (
            <>
              <line
                x1={selectionBox.w / 2}
                x2={selectionBox.w / 2}
                y1={0}
                y2={-30 * screenUnit}
              />
              <circle
                data-mode="rotate"
                className="pointer-events-auto cursor-grab"
                cx={selectionBox.w / 2}
                cy={-30 * screenUnit}
                r={(touch ? 16 : 10) * screenUnit}
                fill="transparent"
                stroke="none"
              />
              <circle
                className="pointer-events-none"
                cx={selectionBox.w / 2}
                cy={-30 * screenUnit}
                r={(touch ? 6 : 4) * screenUnit}
                fill="white"
              />
            </>
          )}
        </g>
      )}
      {children}
      {marquee && (
        <rect
          x={marquee.x}
          y={marquee.y}
          width={marquee.w}
          height={marquee.h}
          fill="#76a9ff33"
          stroke="#76a9ff"
          strokeWidth={screenUnit}
        />
      )}
      {guides?.x !== undefined && (
        <g>
          <line
            x1={guides.x}
            x2={guides.x}
            y1={0}
            y2={height}
            stroke={xGuideColor}
            strokeWidth={1.5 * screenUnit}
            strokeDasharray={guides.xKind === "sibling" ? `${4 * screenUnit} ${3 * screenUnit}` : undefined}
          />
          {guides.xLabel && (
            <text
              x={xLabelRightSide ? guides.x - 6 * screenUnit : guides.x + 6 * screenUnit}
              y={16 * screenUnit}
              textAnchor={xLabelRightSide ? "end" : "start"}
              fill={xGuideColor}
              stroke="#05080f"
              strokeWidth={3 * screenUnit}
              paintOrder="stroke"
              fontSize={11 * screenUnit}
              fontWeight={700}
            >
              {guides.xLabel}
            </text>
          )}
        </g>
      )}
      {guides?.y !== undefined && (
        <g>
          <line
            y1={guides.y}
            y2={guides.y}
            x1={0}
            x2={width}
            stroke={yGuideColor}
            strokeWidth={1.5 * screenUnit}
            strokeDasharray={guides.yKind === "sibling" ? `${4 * screenUnit} ${3 * screenUnit}` : undefined}
          />
          {guides.yLabel && (
            <text
              x={8 * screenUnit}
              y={yLabelBelow ? guides.y + 15 * screenUnit : guides.y - 6 * screenUnit}
              fill={yGuideColor}
              stroke="#05080f"
              strokeWidth={3 * screenUnit}
              paintOrder="stroke"
              fontSize={11 * screenUnit}
              fontWeight={700}
            >
              {guides.yLabel}
            </text>
          )}
        </g>
      )}
    </svg>
  );
}
