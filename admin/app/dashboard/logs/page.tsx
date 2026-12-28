"use client";

import { Fragment, Suspense, useCallback, useEffect, useState } from "react";
import { useSearchParams } from "next/navigation";
import { ChevronDown, ChevronRight, Download, Loader2, Search, X } from "lucide-react";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Card } from "@/components/ui/card";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { DataPagination } from "@/components/ui/data-pagination";
import { useToast } from "@/components/ui/use-toast";
import { adminListAudit, adminExportAudit, type AuditEvent, type AuditFilters } from "@/lib/api";

const CATEGORY: Record<string, { label: string; dot: string }> = {
  dispute: { label: "Dispute", dot: "bg-rose-500" },
  payment: { label: "Payment", dot: "bg-emerald-500" },
  payout: { label: "Payout", dot: "bg-teal-500" },
  contract: { label: "Contract", dot: "bg-sky-500" },
  account: { label: "Account", dot: "bg-amber-500" },
  admin: { label: "Admin change", dot: "bg-violet-500" },
  other: { label: "Other", dot: "bg-slate-400" },
};

const PAYMENT_STATUS: Record<string, string> = {
  held: "Held in escrow",
  releasing: "Being released",
  released: "Paid to freelancer",
  refunded: "Refunded",
  refunding: "Being refunded",
  chargeback: "Chargeback in progress",
};

const META_LABEL: Record<string, string> = {
  reason_code: "Reason", reason_text: "Note from user", late: "Late cancellation",
  starts_at: "Proposed start", refund: "Refund", platform_kept: "Platform kept",
  freelancer_compensation: "Freelancer compensation", compensation_status: "Compensation status",
  description: "Description", attachments: "Attached files", text: "Comment text",
  file_name: "File name", url: "File link", media_type: "File type", comment_id: "Comment ID",
  outcome: "Outcome", payout_action: "Money outcome", remarks: "Admin remarks",
  client_percent: "Client share (%)", custom_amount: "Custom amount", refund_fees: "Fees refunded",
  stripe_charge_id: "Stripe charge", client_fees: "Client fees", freelancer_fees: "Freelancer fees",
  freelancer_receives: "Freelancer receives", platform_earns: "Platform earns", escrow_id: "Escrow ID",
  transfer_reversed: "Earlier payout reversed",
};

const money = (v: string | number | null, currency: string) => {
  if (v === null || v === undefined || v === "") return "";
  const n = Number(v);
  if (isNaN(n)) return "";
  return new Intl.NumberFormat("en-GB", {
    style: "currency",
    currency: (currency || "gbp").toUpperCase(),
  }).format(n);
};

const dayLabel = (iso: string) =>
  new Date(iso).toLocaleDateString("en-GB", { weekday: "long", day: "numeric", month: "long", year: "numeric" });

const timeLabel = (iso: string) =>
  new Date(iso).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" });

const utc = (iso: string) => new Date(iso).toISOString().replace("T", " ").replace(/\.\d+Z$/, " UTC");

const metaValue = (v: unknown): string => {
  if (Array.isArray(v)) return v.join(", ");
  if (typeof v === "boolean") return v ? "Yes" : "No";
  if (typeof v === "object" && v !== null) return JSON.stringify(v);
  const s = String(v);
  return s.replace(/_/g, " ");
};

function Block({ title, rows }: { title: string; rows: Array<[string, string | undefined]> }) {
  const shown = rows.filter(([, v]) => v);
  if (shown.length === 0) return null;
  return (
    <div className="space-y-1.5">
      <p className="text-xs font-semibold uppercase tracking-wide text-slate-400">{title}</p>
      {shown.map(([k, v]) => (
        <div key={k} className="text-sm">
          <span className="text-slate-500">{k}: </span>
          <span className="text-slate-900 break-words">{v}</span>
        </div>
      ))}
    </div>
  );
}

function Details({ e, onScope }: { e: AuditEvent; onScope: (f: Partial<AuditFilters>) => void }) {
  let meta: Record<string, unknown> = {};
  try { meta = e.meta ? JSON.parse(e.meta) : {}; } catch { /* ignore */ }
  const extra = Object.entries(meta).filter(([, v]) => v !== "" && v !== null && v !== undefined && !(Array.isArray(v) && v.length === 0));

  return (
    <div className="space-y-5 bg-slate-50 px-6 py-5 border-t">
      {e.detail && <p className="text-sm text-slate-700 leading-relaxed">{e.detail}</p>}

      <div className="grid gap-6 sm:grid-cols-3">
        <Block
          title="People"
          rows={[
            ["Done by", e.actor_name ? `${e.actor_name}${e.actor_role ? ` (${e.actor_role})` : ""}` : undefined],
            ["Against", e.against_name ? `${e.against_name}${e.against_role ? ` (${e.against_role})` : ""}` : undefined],
            ["Client", e.client_name],
            ["Freelancer", e.freelancer_name],
          ]}
        />
        <Block
          title="Money"
          rows={[
            ["This entry", money(e.amount, e.currency)],
            ["Client paid in total", money(e.payment_total, e.currency)],
            ["Payment is now", PAYMENT_STATUS[e.payment_status] ?? e.payment_status],
          ]}
        />
        <Block
          title="Job"
          rows={[
            ["Job", e.contract_title],
            ["Contract is", e.contract_status],
            ["Dispute is", e.dispute_status],
          ]}
        />
      </div>

      <div className="flex flex-wrap items-center gap-2">
        {e.contract_id && (
          <Button size="sm" variant="outline" onClick={() => onScope({ contract_id: e.contract_id })}>
            Only this job
          </Button>
        )}
        {e.dispute_id && (
          <Button size="sm" variant="outline" onClick={() => onScope({ dispute_id: e.dispute_id })}>
            Only this dispute
          </Button>
        )}
      </div>

      <details className="text-sm">
        <summary className="cursor-pointer text-slate-500 hover:text-slate-800">Technical details for auditors</summary>
        <div className="mt-3 grid gap-x-6 gap-y-1.5 sm:grid-cols-2 text-xs">
          <div><span className="text-slate-500">Exact time: </span>{utc(e.created_at)}</div>
          <div><span className="text-slate-500">Entry type: </span>{e.event_type}</div>
          {e.contract_id && <div className="break-all"><span className="text-slate-500">Contract ID: </span>{e.contract_id}</div>}
          {e.dispute_id && <div className="break-all"><span className="text-slate-500">Dispute ID: </span>{e.dispute_id}</div>}
          {e.payment_id && <div className="break-all"><span className="text-slate-500">Payment ID: </span>{e.payment_id}</div>}
          {e.stripe_ref && <div className="break-all"><span className="text-slate-500">Stripe reference: </span>{e.stripe_ref}</div>}
          {extra.map(([k, v]) => (
            <div key={k} className="break-words sm:col-span-2">
              <span className="text-slate-500">{META_LABEL[k] ?? k.replace(/_/g, " ")}: </span>
              {metaValue(v)}
            </div>
          ))}
        </div>
      </details>
    </div>
  );
}

export default function LogsPage() {
  return (
    <Suspense fallback={null}>
      <LogsContent />
    </Suspense>
  );
}

function LogsContent() {
  const params = useSearchParams();
  const { toast } = useToast();

  const [rows, setRows] = useState<AuditEvent[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [exporting, setExporting] = useState(false);
  const [open, setOpen] = useState<string | null>(null);

  const [search, setSearch] = useState("");
  const [category, setCategory] = useState("all");
  const [fromDate, setFromDate] = useState("");
  const [toDate, setToDate] = useState("");
  const [scope, setScope] = useState<Partial<AuditFilters>>({
    contract_id: params.get("contract_id") ?? undefined,
    dispute_id: params.get("dispute_id") ?? undefined,
    user_id: params.get("user_id") ?? undefined,
  });
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(25);

  const filters = useCallback((): AuditFilters => ({
    search: search || undefined,
    category: category !== "all" ? category : undefined,
    from_date: fromDate || undefined,
    to_date: toDate || undefined,
    ...scope,
  }), [search, category, fromDate, toDate, scope]);

  useEffect(() => {
    setLoading(true);
    const t = setTimeout(() => {
      adminListAudit({ ...filters(), page, limit: pageSize })
        .then((res) => {
          setRows(res.data.data ?? []);
          setTotal(res.data.meta?.total ?? 0);
        })
        .catch(() => toast({ variant: "destructive", title: "Error", description: "Could not load the log." }))
        .finally(() => setLoading(false));
    }, 250);
    return () => clearTimeout(t);
  }, [filters, page, pageSize]);

  useEffect(() => { setPage(1); }, [search, category, fromDate, toDate, scope, pageSize]);

  const scopeText = scope.contract_id ? "one job" : scope.dispute_id ? "one dispute" : scope.user_id ? "one user" : "";
  const hasFilters = search || category !== "all" || fromDate || toDate || scopeText;
  const clear = () => {
    setSearch(""); setCategory("all"); setFromDate(""); setToDate(""); setScope({});
  };

  const exportCsv = async () => {
    setExporting(true);
    try {
      await adminExportAudit(filters());
    } catch {
      toast({ variant: "destructive", title: "Error", description: "Could not export the log." });
    } finally {
      setExporting(false);
    }
  };

  let lastDay = "";

  return (
    <div className="space-y-5 max-w-5xl">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Audit Log</h1>
          <p className="text-sm text-muted-foreground mt-1">
            Everything that happens on disputes and payments, in the order it happened. Entries can&apos;t be changed or deleted.
          </p>
        </div>
        <Button onClick={exportCsv} disabled={exporting} variant="outline" size="sm" className="gap-2">
          {exporting ? <Loader2 className="h-4 w-4 animate-spin" /> : <Download className="h-4 w-4" />}
          Export CSV
        </Button>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <div className="relative min-w-[240px] flex-1">
          <Search className="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground" />
          <Input
            placeholder="Search a name, job or reference"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            className="pl-9 bg-white"
          />
        </div>
        <Select value={category} onValueChange={setCategory}>
          <SelectTrigger className="w-[160px] bg-white"><SelectValue placeholder="Type" /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">Everything</SelectItem>
            <SelectItem value="dispute">Disputes</SelectItem>
            <SelectItem value="payment">Payments</SelectItem>
            <SelectItem value="payout">Payouts</SelectItem>
            <SelectItem value="contract">Contracts</SelectItem>
            <SelectItem value="account">Accounts and strikes</SelectItem>
            <SelectItem value="admin">Admin changes</SelectItem>
          </SelectContent>
        </Select>
        <Input type="date" value={fromDate} onChange={(e) => setFromDate(e.target.value)} className="w-[150px] bg-white" />
        <span className="text-muted-foreground text-sm">to</span>
        <Input type="date" value={toDate} onChange={(e) => setToDate(e.target.value)} className="w-[150px] bg-white" />
        {hasFilters && (
          <Button variant="ghost" size="sm" onClick={clear} className="gap-1 text-slate-600">
            <X className="h-4 w-4" /> Clear
          </Button>
        )}
      </div>

      {scopeText && (
        <div className="flex items-center justify-between rounded-md border border-sky-200 bg-sky-50 px-4 py-2 text-sm text-sky-900">
          <span>Showing only the entries for {scopeText}.</span>
          <button className="font-medium underline" onClick={() => setScope({})}>Show everything</button>
        </div>
      )}

      <Card className="overflow-hidden">
        {loading ? (
          <div className="divide-y">
            {Array.from({ length: 6 }).map((_, i) => (
              <div key={i} className="px-6 py-4"><Skeleton className="h-4 w-3/4" /></div>
            ))}
          </div>
        ) : rows.length === 0 ? (
          <p className="py-16 text-center text-sm text-muted-foreground">
            Nothing to show. Entries appear here from the moment this log went live.
          </p>
        ) : (
          <div>
            {rows.map((e) => {
              const day = dayLabel(e.created_at);
              const header = day !== lastDay;
              lastDay = day;
              const isOpen = open === e.id;
              const cat = CATEGORY[e.category] ?? CATEGORY.other;
              const amount = money(e.amount, e.currency);
              return (
                <Fragment key={e.id}>
                  {header && (
                    <div className="bg-slate-50 px-6 py-2 text-xs font-semibold uppercase tracking-wide text-slate-500 border-b">
                      {day}
                    </div>
                  )}
                  <button
                    type="button"
                    onClick={() => setOpen(isOpen ? null : e.id)}
                    className="flex w-full items-start gap-4 px-6 py-4 text-left border-b hover:bg-slate-50 transition-colors"
                  >
                    <span className="w-12 shrink-0 pt-0.5 text-sm tabular-nums text-slate-500">{timeLabel(e.created_at)}</span>
                    <span className="min-w-0 flex-1">
                      <span className="block text-sm text-slate-900 leading-relaxed">{e.summary}</span>
                      <span className="mt-1 flex items-center gap-2 text-xs text-slate-500">
                        <span className={`h-2 w-2 rounded-full ${cat.dot}`} />
                        {cat.label}
                        {e.contract_title && <span>· {e.contract_title}</span>}
                      </span>
                    </span>
                    {amount && <span className="shrink-0 pt-0.5 text-sm font-semibold text-slate-900">{amount}</span>}
                    <span className="shrink-0 pt-0.5 text-slate-400">
                      {isOpen ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                    </span>
                  </button>
                  {isOpen && <Details e={e} onScope={(f) => { setScope(f); setOpen(null); window.scrollTo?.({ top: 0 }); }} />}
                </Fragment>
              );
            })}
          </div>
        )}
        {!loading && rows.length > 0 && (
          <DataPagination
            total={total}
            page={page}
            pageSize={pageSize}
            onPageChange={setPage}
            onPageSizeChange={setPageSize}
          />
        )}
      </Card>
    </div>
  );
}
