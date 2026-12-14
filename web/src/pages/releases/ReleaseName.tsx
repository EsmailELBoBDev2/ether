import { Fragment } from "react";

export function ReleaseName({ name }: { name: string }) {
  return (
    <span className="block font-mono text-xs text-fg [overflow-wrap:anywhere]">
      {name.split(/([._-]+)/).map((part, index) =>
        index % 2 === 0 ? (
          part
        ) : (
          <Fragment key={index}>
            {part}
            <wbr />
          </Fragment>
        ),
      )}
    </span>
  );
}
