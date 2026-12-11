import { Button } from "@braedonsaunders/appkit-ui";
import { ShieldCheck } from "lucide-react";
import { useCallback, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useApp } from "../../app-context";
import { DomainPage, useRouteTab, type PageTab } from "../../components/layout";
import { t, tc } from "../../i18n";
import { canReadProblems, useProblemCounts, type ProblemList as Counts } from "../../lib/problems";
import Logs from "../Logs";
import { ProblemList } from "./ProblemList";
import { ServerChecksDrawer, ServerChecksStatus } from "./ServerChecks";

type ProblemsTab = "open" | "resolved" | "logs";

/**
 * Problems: what Ether noticed going wrong, one entry per cause, open or
 * resolved, plus the live server logs.
 */
export default function Problems() {
  const { boot } = useApp();
  const admins = boot.admins;
  const owner = !admins;
  const canList = canReadProblems(admins);
  const canChange =
    !admins || admins.role.fullAccess || admins.role.permissions.includes("server.manage");
  const canReadLogs =
    !admins || admins.role.fullAccess || admins.role.permissions.includes("logs.view");
  const summary = useProblemCounts(canList);
  const [counts, setCounts] = useState<Counts["counts"] | null>(null);
  const onCounts = useCallback((next: Counts["counts"]) => setCounts(next), []);
  const open = counts?.open ?? summary?.open;
  const tabs: PageTab[] = [
    ...(canList
      ? [
          { key: "open", label: tc("problems tab", "Open"), count: open || undefined },
          { key: "resolved", label: tc("problems tab", "Resolved") },
        ]
      : []),
    ...(canReadLogs ? [{ key: "logs", label: t("Logs") }] : []),
  ];
  const tab = useRouteTab(tabs as { key: ProblemsTab }[]);
  const [params, setParams] = useSearchParams();
  const checksOpen = owner && params.get("checks") === "1";
  const [checksRevision, setChecksRevision] = useState(0);
  const setChecks = (on: boolean) => {
    if (!on) setChecksRevision((r) => r + 1);
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (on) next.set("checks", "1");
        else next.delete("checks");
        return next;
      },
      { preventScrollReset: true },
    );
  };
  return (
    <DomainPage
      title={t("Problems")}
      base="/problems"
      tabs={tabs}
      active={tab}
      actions={
        owner ? (
          <Button
            variant="outline"
            size="sm"
            aria-haspopup="dialog"
            onClick={() => setChecks(true)}
          >
            <ShieldCheck size={14} /> {t("Server checks")}
          </Button>
        ) : undefined
      }
      status={
        owner ? (
          <ServerChecksStatus onOpen={() => setChecks(true)} revision={checksRevision} />
        ) : undefined
      }
    >
      {tab === "open" || tab === "resolved" ? (
        <ProblemList key={tab} status={tab} canChange={canChange} onCounts={onCounts} />
      ) : null}
      {tab === "logs" ? <Logs /> : null}
      {owner ? <ServerChecksDrawer open={checksOpen} onClose={() => setChecks(false)} /> : null}
    </DomainPage>
  );
}
