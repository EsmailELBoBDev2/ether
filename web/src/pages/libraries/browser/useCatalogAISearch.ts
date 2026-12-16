import { useCallback, useEffect, useRef, useState } from "react";
import { fetchAgentStatus, cancelAgentTurn } from "../../../components/agent/agentApi";
import { apiStream } from "../../../lib/api";
import type { CollectionSpec, TitleCard } from "../../../lib/contract";
import { normalizeSpec } from "../../../lib/rules";
import { useAsync } from "../../../lib/hooks";
import { readAgentStream } from "../../plugins/LiveStage";

export interface AISearchResult {
  key: string;
  query: string;
  busy: boolean;
  text: string;
  spec?: CollectionSpec;
  items?: TitleCard[];
  error: boolean;
}

const SEARCH_WAIT_MS = 16_000;

/** The collection builder's draft/evaluate/refine loop, as a temporary search.
 * No spec is saved and no catalogue filter chips are created. */
export function useCatalogAISearch(key: string, query: string, mediaType: string) {
  const capability = useAsync(() => fetchAgentStatus(), []);
  const [result, setResult] = useState<AISearchResult | null>(null);
  const current = useRef<{ controller: AbortController; turn?: string } | null>(null);
  const stop = useCallback(() => {
    const run = current.current;
    if (!run) return;
    run.controller.abort();
    if (run.turn) void cancelAgentTurn(run.turn).catch(() => {});
    current.current = null;
    setResult((previous) => (previous ? { ...previous, busy: false } : null));
  }, []);
  useEffect(() => {
    stop();
    setResult(null);
    return stop;
  }, [key, stop]);

  const start = useCallback(async () => {
    if (!capability.data?.enabled || !query.trim()) return;
    stop();
    const run: { controller: AbortController; turn?: string } = {
      controller: new AbortController(),
    };
    current.current = run;
    const signal = run.controller.signal;
    const live = () => current.current === run && !signal.aborted;
    const update = (patch: Partial<AISearchResult>) => {
      if (live())
        setResult((previous) => (previous?.key === key ? { ...previous, ...patch } : previous));
    };
    setResult({ key, query, busy: true, text: "", error: false });
    let hasDraft = false;
    let streamError = false;
    let text = "";
    const deadline = window.setTimeout(() => {
      if (live()) stop();
    }, SEARCH_WAIT_MS);
    try {
      const response = await apiStream("/agent/turn", {
        method: "POST",
        signal,
        body: JSON.stringify({
          prompt: query,
          context: { route: "/catalog/search", mediaType: mediaType || "movie" },
        }),
      });
      if (!response.ok || !response.body) throw new Error("AI search unavailable");
      await readAgentStream(response, (chunk) => {
        if (!live()) return;
        if (chunk.type === "start") run.turn = chunk.messageId;
        if (chunk.type === "text-start") text = "";
        if (chunk.type === "text-delta") {
          text = (text + (chunk.delta || "")).slice(-4000);
          update({ text });
        }
        if (chunk.type === "error") streamError = true;
        if (chunk.type === "data-catalog-search-preview") {
          const { spec, items } = chunk.data as { spec: CollectionSpec; items: TitleCard[] };
          hasDraft = true;
          update({ spec: items.length ? normalizeSpec(spec) : undefined, items, error: false });
        }
      });
      if (streamError || !hasDraft) update({ error: true });
    } catch {
      if (!signal.aborted) update({ error: true });
    } finally {
      window.clearTimeout(deadline);
      update({ busy: false });
      if (current.current === run) current.current = null;
    }
  }, [key, query, mediaType, capability.data?.enabled, stop]);
  return {
    enabled: capability.data?.enabled === true,
    checking: capability.loading,
    result: result?.key === key ? result : null,
    start,
    stop,
  };
}
