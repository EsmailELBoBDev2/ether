import { useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Button, Input, Popover } from "@braedonsaunders/appkit-ui";
import {
  ChevronDown,
  ChevronRight,
  Copy,
  Eye,
  EyeOff,
  GripVertical,
  Lock,
  MoreHorizontal,
  Pencil,
  Square,
  Trash2,
  Unlock,
} from "lucide-react";
import { t } from "../../i18n";
import type { StudioLayerNode } from "./types";

export type StudioLayersProps = {
  /** Optional section heading. Defaults to localized "Layers"; pass "" to omit heading. */
  title?: string;
  /** Accessible label for the tree container. */
  ariaLabel?: string;
  /** Layer tree nodes. By default (`reverseOrder = true`) pass in bottom-to-top paint order. */
  nodes: StudioLayerNode[];
  selected: string[];
  onSelect(ids: string[]): void;
  onToggleHidden?(id: string): void;
  onToggleLocked?(id: string): void;
  onRename?(id: string, name: string): void;
  onDuplicate?(id: string): void;
  onDelete?(id: string): void;
  onReorder?(
    dragId: string,
    targetId: string,
    opts: { parentId?: string; index: number; intoGroup?: boolean },
  ): void;
  /**
   * When true (default), renders arrays in reverse so the last (topmost painted) layer
   * appears at the top of the list. Set to false to render in array order directly.
   */
  reverseOrder?: boolean;
  emptyState?: ReactNode;
  headerAction?: ReactNode;
};

function findAncestorIds(
  nodes: StudioLayerNode[],
  targetId: string,
  trail: string[] = [],
): string[] | null {
  for (const node of nodes) {
    if (node.id === targetId) return trail;
    if (node.children) {
      const found = findAncestorIds(node.children, targetId, [...trail, node.id]);
      if (found) return found;
    }
  }
  return null;
}

function treeHasGroups(nodes: StudioLayerNode[]): boolean {
  return nodes.some((node) => node.children !== undefined);
}

function flattenVisible(
  nodes: StudioLayerNode[],
  expanded: string[],
  reverseOrder: boolean,
): StudioLayerNode[] {
  const ordered = reverseOrder ? [...nodes].reverse() : nodes;
  const result: StudioLayerNode[] = [];
  for (const node of ordered) {
    result.push(node);
    if (node.children && expanded.includes(node.id)) {
      result.push(...flattenVisible(node.children, expanded, reverseOrder));
    }
  }
  return result;
}

/**
 * Shared layer stack/tree panel for studio editors.
 * Supports drag-and-drop reorder, collapsible groups, visibility/lock toggles,
 * inline double-click rename, contextual actions menu, and keyboard tree navigation.
 */
export function StudioLayers({
  title,
  ariaLabel,
  nodes,
  selected,
  onSelect,
  onToggleHidden,
  onToggleLocked,
  onRename,
  onDuplicate,
  onDelete,
  onReorder,
  reverseOrder = true,
  emptyState,
  headerAction,
}: StudioLayersProps) {
  const [expanded, setExpanded] = useState<string[]>(() =>
    nodes.filter((n) => n.children !== undefined).map((n) => n.id),
  );
  const [rename, setRename] = useState<{ id: string; value: string } | null>(null);
  const [menu, setMenu] = useState("");
  const rowRefs = useRef(new Map<string, HTMLDivElement>());
  const hasGroups = useMemo(() => treeHasGroups(nodes), [nodes]);

  useEffect(() => {
    const parents = selected.flatMap((id) => findAncestorIds(nodes, id) ?? []);
    if (parents.length) {
      setExpanded((current) => {
        const merged = [...new Set([...current, ...parents])];
        return merged.length === current.length ? current : merged;
      });
    }
    const frame = requestAnimationFrame(() => {
      rowRefs.current
        .get(selected[0] ?? "")
        ?.scrollIntoView({ block: "nearest", inline: "nearest" });
    });
    return () => cancelAnimationFrame(frame);
  }, [selected, nodes]);

  const handleTreeKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if ((e.target as HTMLElement).closest("input, textarea")) return;
    if (
      e.key !== "ArrowDown" &&
      e.key !== "ArrowUp" &&
      e.key !== "ArrowLeft" &&
      e.key !== "ArrowRight"
    ) {
      return;
    }

    const visible = flattenVisible(nodes, expanded, reverseOrder);
    if (!visible.length) return;
    const currentIndex = visible.findIndex((n) => n.id === selected[0]);

    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const nextIndex =
        currentIndex < 0
          ? 0
          : Math.max(0, Math.min(visible.length - 1, currentIndex + (e.key === "ArrowDown" ? 1 : -1)));
      const next = visible[nextIndex];
      if (next) onSelect([next.id]);
      return;
    }

    const current = currentIndex >= 0 ? visible[currentIndex] : undefined;
    if (!current || current.children === undefined) return;
    if (e.key === "ArrowRight" && !expanded.includes(current.id)) {
      e.preventDefault();
      setExpanded((c) => [...c, current.id]);
    } else if (e.key === "ArrowLeft" && expanded.includes(current.id)) {
      e.preventDefault();
      setExpanded((c) => c.filter((id) => id !== current.id));
    }
  };

  const renderRows = (list: StudioLayerNode[], parentId?: string, depth = 0): ReactNode => {
    const ordered = reverseOrder ? [...list].reverse() : list;
    return ordered.map((node) => {
      const isSelected = selected.includes(node.id);
      const isGroup = node.children !== undefined;
      const isExpanded = expanded.includes(node.id);
      const allowRename = Boolean(onRename) && node.canRename !== false;
      const allowDuplicate = Boolean(onDuplicate) && node.canDuplicate !== false;
      const allowDelete = Boolean(onDelete) && node.canDelete !== false;
      const hasActions = allowRename || allowDuplicate || allowDelete;
      const Icon = node.icon ?? Square;
      const originalIndex = list.indexOf(node);

      return (
        <div
          key={node.id}
          role="treeitem"
          aria-level={depth + 1}
          aria-selected={isSelected}
          aria-expanded={isGroup ? isExpanded : undefined}
        >
          <div
            ref={(el) => {
              if (el) rowRefs.current.set(node.id, el);
              else rowRefs.current.delete(node.id);
            }}
            draggable={Boolean(onReorder)}
            onDragStart={(e) => {
              if (!onReorder) return;
              e.dataTransfer.setData("text/plain", node.id);
            }}
            onDragOver={(e) => {
              if (onReorder) e.preventDefault();
            }}
            onDrop={(e) => {
              if (!onReorder) return;
              e.preventDefault();
              const dragId = e.dataTransfer.getData("text/plain");
              if (!dragId || dragId === node.id) return;
              const intoGroup = e.shiftKey && isGroup;
              onReorder(dragId, node.id, {
                parentId: intoGroup ? node.id : parentId,
                index: intoGroup ? (node.children?.length ?? 0) : originalIndex,
                intoGroup,
              });
            }}
            onContextMenu={(e) => {
              if (!hasActions) return;
              e.preventDefault();
              setMenu(node.id);
            }}
            className={`group flex h-8 items-center gap-1 rounded-md pr-1 text-fg-muted transition-colors ${isSelected ? "bg-primary-subtle text-primary" : "hover:bg-surface-hover"}`}
            style={{
              paddingLeft: depth * 12 + 2,
              borderLeft: depth ? "1px solid var(--color-border)" : undefined,
            }}
          >
            {onReorder && (
              <GripVertical
                size={10}
                className="shrink-0 cursor-grab opacity-0 group-hover:opacity-50"
              />
            )}
            {isGroup ? (
              <button
                type="button"
                className="shrink-0 rounded p-0.5 hover:bg-surface-hover"
                aria-label={isExpanded ? t("Collapse group") : t("Expand group")}
                onClick={() =>
                  setExpanded((c) =>
                    c.includes(node.id) ? c.filter((id) => id !== node.id) : [...c, node.id],
                  )
                }
              >
                {isExpanded ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              </button>
            ) : hasGroups ? (
              <span className="w-4 shrink-0" />
            ) : null}
            <Icon size={13} className="mr-1 shrink-0 opacity-70" />
            {rename?.id === node.id && allowRename ? (
              <Input
                autoFocus
                aria-label={t("Layer name")}
                value={rename.value}
                onChange={(e) => {
                  const next = e.target.value;
                  setRename({ id: node.id, value: next });
                  onRename?.(node.id, next);
                }}
                onBlur={() => setRename(null)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" || e.key === "Escape") setRename(null);
                }}
              />
            ) : (
              <button
                type="button"
                className="flex min-w-0 flex-1 items-baseline gap-1.5 text-left text-xs text-fg"
                onDoubleClick={() => {
                  if (allowRename) setRename({ id: node.id, value: node.label });
                }}
                onClick={(e) =>
                  onSelect(e.shiftKey ? [...new Set([...selected, node.id])] : [node.id])
                }
              >
                <span className="truncate">{node.label}</span>
                {node.subtitle && (
                  <span className="shrink-0 truncate text-[10px] text-fg-muted">
                    {node.subtitle}
                  </span>
                )}
              </button>
            )}
            {onToggleHidden && (
              <button
                type="button"
                className={`rounded p-1 hover:bg-surface-hover ${node.hidden ? "text-primary" : "opacity-0 group-hover:opacity-100 group-focus-within:opacity-100"}`}
                aria-label={node.hidden ? t("Show layer") : t("Hide layer")}
                onClick={() => onToggleHidden(node.id)}
              >
                {node.hidden ? <EyeOff size={12} /> : <Eye size={12} />}
              </button>
            )}
            {onToggleLocked && (
              <button
                type="button"
                className={`rounded p-1 hover:bg-surface-hover ${node.locked ? "text-primary" : "opacity-0 group-hover:opacity-100 group-focus-within:opacity-100"}`}
                aria-label={node.locked ? t("Unlock layer") : t("Lock layer")}
                onClick={() => onToggleLocked(node.id)}
              >
                {node.locked ? <Lock size={12} /> : <Unlock size={12} />}
              </button>
            )}
            {hasActions && (
              <Popover
                open={menu === node.id}
                onOpenChange={(open) => setMenu(open ? node.id : "")}
                className="w-44 p-1"
                trigger={
                  <button
                    type="button"
                    className="rounded p-1 opacity-0 hover:bg-surface-hover group-hover:opacity-100 group-focus-within:opacity-100"
                    aria-label={t("Layer actions")}
                    onClick={() => setMenu(menu === node.id ? "" : node.id)}
                  >
                    <MoreHorizontal size={12} />
                  </button>
                }
              >
                {allowRename && (
                  <Button
                    size="sm"
                    variant="ghost"
                    className="w-full justify-start gap-2"
                    onClick={() => {
                      setRename({ id: node.id, value: node.label });
                      setMenu("");
                    }}
                  >
                    <Pencil size={13} />
                    {t("Rename")}
                  </Button>
                )}
                {allowDuplicate && (
                  <Button
                    size="sm"
                    variant="ghost"
                    className="w-full justify-start gap-2"
                    onClick={() => {
                      onDuplicate?.(node.id);
                      setMenu("");
                    }}
                  >
                    <Copy size={13} />
                    {t("Duplicate")}
                  </Button>
                )}
                {allowDelete && (
                  <Button
                    size="sm"
                    variant="ghost"
                    className="w-full justify-start gap-2 text-danger"
                    onClick={() => {
                      onDelete?.(node.id);
                      setMenu("");
                    }}
                  >
                    <Trash2 size={13} />
                    {t("Delete")}
                  </Button>
                )}
              </Popover>
            )}
          </div>
          {node.children && isExpanded && (
            <div role="group">{renderRows(node.children, node.id, depth + 1)}</div>
          )}
        </div>
      );
    });
  };

  const heading = title === undefined ? t("Layers") : title;

  return (
    <section aria-label={heading || ariaLabel || t("Layers")} className="space-y-3">
      {(heading || headerAction) && (
        <div className="flex items-center justify-between gap-2">
          {heading && (
            <h3 className="text-[11px] font-semibold uppercase tracking-wider text-fg-muted">
              {heading}
            </h3>
          )}
          {headerAction}
        </div>
      )}
      {nodes.length === 0 && emptyState ? (
        emptyState
      ) : (
        <div
          role="tree"
          aria-label={ariaLabel ?? (heading || t("Layers"))}
          onKeyDown={handleTreeKeyDown}
        >
          {renderRows(nodes)}
        </div>
      )}
    </section>
  );
}
