import { cn } from "@braedonsaunders/appkit-ui";
import type { ButtonHTMLAttributes, ReactNode } from "react";

export function ArtworkGallery({
  columns = 4,
  children,
  label,
}: {
  columns?: 2 | 3 | 4;
  children: ReactNode;
  label?: string;
}) {
  return (
    <div
      aria-label={label}
      role={label ? "group" : undefined}
      className={cn(
        "grid grid-cols-2 gap-3",
        columns === 3 && "sm:grid-cols-3",
        columns === 4 && "sm:grid-cols-4",
      )}
    >
      {children}
    </div>
  );
}

export function ArtworkGalleryTile({
  image,
  caption,
  marker,
  action,
  selected,
}: {
  image: ReactNode;
  caption?: ReactNode;
  marker?: ReactNode;
  action: ButtonHTMLAttributes<HTMLButtonElement>;
  selected?: boolean;
}) {
  return (
    <div className="min-w-0 space-y-2">
      <div
        className={cn(
          "relative isolate overflow-hidden rounded-lg border-2",
          selected ? "border-primary" : "border-transparent",
          "focus-within:ring-2 focus-within:ring-ring/50",
        )}
      >
        {image}
        <button type="button" {...action} className="absolute inset-0 focus:outline-none" />
        {marker ? (
          <span className="pointer-events-none absolute left-1.5 top-1.5 inline-flex items-center gap-1 rounded bg-primary px-1.5 py-0.5 text-[11px] font-medium text-primary-fg">
            {marker}
          </span>
        ) : null}
      </div>
      {caption}
    </div>
  );
}
