import { cn } from "@braedonsaunders/appkit-ui";
import { Film, RotateCcw } from "lucide-react";
import {
  createContext,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { Artwork } from "../../../components/Artwork";
import { t } from "../../../i18n";
import { ApiError, consoleImage } from "../../../lib/api";

const MAX_ACTIVE_THUMBNAILS = 4;
type Task = () => Promise<void>;

function createThumbnailQueue() {
  let active = 0;
  const waiting = new Set<Task>();
  function run() {
    while (active < MAX_ACTIVE_THUMBNAILS && waiting.size > 0) {
      const task = waiting.values().next().value!;
      waiting.delete(task);
      active++;
      void task().finally(() => {
        active--;
        run();
      });
    }
  }
  return (task: Task) => {
    waiting.add(task);
    run();
    return () => waiting.delete(task);
  };
}

const ThumbnailQueue = createContext<ReturnType<typeof createThumbnailQueue> | null>(null);

export function MediuxThumbnailScope({ children }: { children: ReactNode }) {
  const queue = useMemo(createThumbnailQueue, []);
  return <ThumbnailQueue.Provider value={queue}>{children}</ThumbnailQueue.Provider>;
}

type ThumbnailProps = {
  src: string;
  identity: string;
  alt: string;
  className: string;
  compact?: boolean;
  onMissing?: () => void;
};

/** Asset identity outlives the short-lived preview URL that authorizes a fetch. */
export function MediuxThumbnail({ src, alt, className, ...props }: ThumbnailProps) {
  if (src.startsWith("data:"))
    return <Artwork src={src} alt={alt} className={className} imgClassName="object-contain" />;
  return <FetchedThumbnail src={src} alt={alt} className={className} {...props} />;
}

function FetchedThumbnail({ src, identity, alt, className, compact, onMissing }: ThumbnailProps) {
  const queue = useContext(ThumbnailQueue);
  const holder = useRef<HTMLDivElement>(null);
  const source = useRef(src);
  source.current = src;
  const missing = useRef(onMissing);
  missing.current = onMissing;
  const [visible, setVisible] = useState(false);
  const [attempt, retry] = useState(0);
  const [loaded, setLoaded] = useState<{ identity: string; url: string }>();
  const [failure, setFailure] = useState<{ identity: string; attempt: number }>();
  const failed = failure?.identity === identity && failure.attempt === attempt;

  useEffect(() => {
    if (typeof IntersectionObserver === "undefined") {
      setVisible(true);
      return;
    }
    const observer = new IntersectionObserver(([entry]) =>
      setVisible(Boolean(entry?.isIntersecting)),
    );
    if (holder.current) observer.observe(holder.current);
    return () => observer.disconnect();
  }, []);

  useEffect(() => {
    if (!visible || !queue || failed || loaded?.identity === identity) return;
    const ctl = new AbortController();
    const dequeue = queue(async () => {
      try {
        const response = await consoleImage(source.current, ctl.signal);
        const blob = await response.blob();
        if (!blob.type.startsWith("image/")) throw new Error("Invalid thumbnail content type");
        if (!ctl.signal.aborted) setLoaded({ identity, url: URL.createObjectURL(blob) });
      } catch (error) {
        if (ctl.signal.aborted) return;
        if (error instanceof ApiError && error.status === 404 && missing.current) {
          missing.current();
        } else {
          setFailure({ identity, attempt });
        }
      }
    });
    return () => {
      ctl.abort();
      dequeue();
    };
  }, [visible, queue, identity, failed, loaded, attempt]);

  useEffect(() => {
    return () => {
      if (loaded) URL.revokeObjectURL(loaded.url);
    };
  }, [loaded]);

  return (
    <div ref={holder} className={cn("relative overflow-hidden bg-bg-subtle", className)}>
      {loaded ? (
        <img
          src={loaded.url}
          alt={alt}
          className="size-full object-contain"
          draggable={false}
          onError={() => {
            setLoaded(undefined);
            setFailure({ identity, attempt });
          }}
        />
      ) : (
        <div className="absolute inset-0 grid place-items-center" aria-hidden="true">
          <Film size={18} className="text-fg-subtle" />
        </div>
      )}
      {failed ? (
        <button
          type="button"
          className={cn(
            "absolute z-10 rounded border border-border bg-surface text-xs text-fg focus-visible:ring-2 focus-visible:ring-ring",
            compact ? "inset-0 grid place-items-center" : "bottom-1 left-1 px-1.5 py-0.5",
          )}
          onClick={() => retry((n) => n + 1)}
        >
          {compact ? <RotateCcw size={12} aria-hidden="true" /> : null}
          <span className={compact ? "sr-only" : undefined}>{t("Retry")}</span>
          <span className="sr-only"> {alt}</span>
        </button>
      ) : null}
    </div>
  );
}
