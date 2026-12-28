"use client";

import { Fragment, Suspense, useCallback, useEffect, useState } from "react";
import { useSearchParams } from "next/navigation";
import { ChevronDown, ChevronRight, Download, Loader2, Search, ShieldCheck, X } from "lucide-react";
import {
  Table, TableBody, TableCell, TableHead, TableHeader, TableRow,
} from "@/components/ui/table";
import { Input } from "@/components/ui/input";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import { DataPagination } from "@/components/ui/data-pagination";
import { useToast } from "@/components/ui/use-toast";
import { adminListAudit, adminExportAudit, type AuditEvent, type AuditFilters } from "@/lib/api";

const CATEGORY_LABEL: Record<string, string> = {
  dispute: "Dispute",
  payment: "Payment",
  payout: "Payout",
  contract: "Contract",
  account: "Account",
  admin: "Admin change",
  other: "Other",
};

const CATEGORY_STYLE: Record<string, string> = {
  dispute: "bg-red-100 text-red-700 dark:bg-red-900 dark:text-red-300",
  payment: "bg-green-100 text-green-700 dark:bg-green-900 dark:text-green-300",
  payout: "bg-emerald-100 text-emerald-700 dark:bg-emerald-900 dark:text-emerald-300",
  contract: "bg-blue-100 text-blue-700 dark:bg-blue-900 dark:text-blue-300",
  account: "bg-amber-100 text-amber-700 dark:bg-amber-900 dark:text-amber-300",
  admin: "bg-purple-100 text-purple-700 dark:bg-purple-900 dark:text-purple-300",
  other: "bg-muted text-muted-foreground",
};

const ROLE_STYLE: Record<string, string> = {
  client: "bg-blue-100 text-blue-700",
  freelancer: "bg-purple-100 text-purple-700",
  admin: "bg-gray-200 text-gray-800",
  system: "bg-gray-100 text-gray-600",
  stripe: "bg-indigo-100 text-indigo-700",
  user: "bg-gray-100 text-gray-600",
};

const PAYMENT_STATUS_LABEL: Record<string, string> = {
  held: "Held in escrow",
  releasing: "Releasing",
  released: "Paid to freelancer",
  refunded: "Refunded",
  refunding: "Refunding",
  chargeback: "Chargeback",
};

const money = (v: string | number | null, currency: string) => {
  if (v === null || v === undefined || v === "") return "—";
  const n = Number(v);
  if (isNaN(n)) return "—";
  return new Intl.NumberFormat("en-GB", {
    style: "currency",
    currency: (currency || "gbp").toUpperCase(),
  }).format(n);
};

const when = (iso: string) => {
  const d = new Date(iso);
  return {
    local: d.toLocaleString("en-GB", {
      day: "2-digit", month: "short", year: "numeric",
      hour: "2-digit", minute: "2-digit", second: "2-digit",
    }),
    utc: d.toISOString().replace("T", " ").replace(/\.\d+Z$/, " UTC"),
  };
};

function Role({ role }: { role: string }) {
  if (!role) return null;
  return (
    <span className={`ml-1 rounded-full px-1.5 py-0.5 text-[10px] font-medium capitalize ${ROLE_STYLE[role] ?? ROLE_STYLE.user}`}>
      {role}
    </span>
  );
}

function Field({ label, value }: { label: string; value?: React.ReactNode }) {
  if (value === undefined || value === null || value === "" || value === "—") return null;
  return (
    <div>
      <p className="text-xs text-muted-foreground">{label}</p>
      <p className="text-sm break-all">{value}</p>
    </div>
  );
}

function Details({ e, onFilter }: { e: AuditEvent; onFilter: (f: Partial<AuditFilters>) => void }) {
  let meta: Record<string, unknown> = {};
  try { meta = e.meta ? JSON.parse(e.meta) : {}; } catch { /* ignore */ }
  const t = when(e.created_at);
  return (
    <div className="grid gap-4 p-4 sm:grid-cols-2 lg:grid-cols-4 bg-muted/30">
      <Field label="Exact time" value={`${t.utc} (your time: ${t.local})`} />
      <Field label="Event" value={e.event_type} />
      <Field label="Client" value={e.client_name} />
      <Field label="Freelancer" value={e.freelancer_name} />
      <Field label="Contract" value={e.contract_title} />
      <Field label="Contract status" value={e.contract_status} />
      <Field label="Dispute status" value={e.dispute_status} />
      <Field label="Total paid by client" value={money(e.payment_total, e.currency)} />
      <Field label="Payment status" value={PAYMENT_STATUS_LABEL[e.payment_status] ?? e.payment_status} />
      <Field label="Escrow status" value={PAYMENT_STATUS_LABEL[e.escrow_status] ?? e.escrow_status} />
      <Field label="Stripe reference" value={e.stripe_ref} />
      <Field label="Payment / reference ID" value={e.payment_id} />
      <Field label="Contract ID" value={e.contract_id} />
      <Field label="Dispute ID" value={e.dispute_id} />
      {e.detail && (
        <div className="sm:col-span-2 lg:col-span-4">
          <p className="text-xs text-muted-foreground">Details</p>
          <p className="text-sm whitespace-pre-wrap">{e.detail}</p>
        </div>
      )}
      {Object.keys(meta).length > 0 && (
        <div className="sm:col-span-2 lg:col-span-4">
          <p className="text-xs text-muted-foreground mb-1">Recorded data</p>
          <div className="rounded-md border bg-background p-3 text-xs space-y-1">
            {Object.entries(meta).map(([k, v]) => (
              <div key={k} className="flex gap-2">
                <span className="w-44 shrink-0 text-muted-foreground">{k.replace(/_/g, " ")}</span>
                <span className="break-all whitespace-pre-wrap">
                  {typeof v === "object" ? JSON.stringify(v) : String(v)}
                </span>
              </div>
            ))}
          </div>
        </div>
      )}
      <div className="sm:col-span-2 lg:col-span-4 flex flex-wrap gap-2">
        {e.contract_id && (
          <Button size="sm" variant="outline" onClick={() => onFilter({ contract_id: e.contract_id })}>
            Show everything on this contract
          </Button>
        )}
        {e.dispute_id && (
          <Button size="sm" variant="outline" onClick={() => onFilter({ dispute_id: e.dispute_id })}>
            Show everything on this dispute
          </Button>
        )}
      </div>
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

  const scoped = Object.values(scope).some(Boolean);
  const hasFilters = search || category !== "all" || fromDate || toDate || scoped;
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

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-2xl font-bold tracking-tight">Audit Log</h1>
          <p className="text-muted-foreground max-w-3xl">
            A permanent, time-stamped record of every dispute, piece of evidence, decision, payment, refund and
            payout. Entries cannot be edited or deleted. Click a row to see the full details.
          </p>
        </div>
        <Button onClick={exportCsv} disabled={exporting} variant="outline" className="gap-2">
          {exporting ? <Loader2 className="h-4 w-4 animate-spin" /> : <Download className="h-4 w-4" />}
          Export CSV
        </Button>
      </div>

      <Card>
        <CardHeader>
          <div className="flex flex-wrap items-center gap-3">
            <div className="relative min-w-[240px] flex-1">
              <Search className="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground" />
              <Input
                placeholder="Search by name, job, contract ID, dispute ID or Stripe reference..."
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                className="pl-9"
              />
            </div>
            <Select value={category} onValueChange={setCategory}>
              <SelectTrigger className="w-[170px]"><SelectValue placeholder="Type" /></SelectTrigger>
              <SelectContent>
                <SelectItem value="all">All types</SelectItem>
                <SelectItem value="dispute">Disputes</SelectItem>
                <SelectItem value="payment">Payments</SelectItem>
                <SelectItem value="payout">Payouts</SelectItem>
                <SelectItem value="contract">Contracts</SelectItem>
                <SelectItem value="account">Accounts and strikes</SelectItem>
                <SelectItem value="admin">Admin changes</SelectItem>
              </SelectContent>
            </Select>
            <div className="flex items-center gap-2">
              <Input type="date" value={fromDate} onChange={(e) => setFromDate(e.target.value)} className="w-[150px]" />
              <span className="text-muted-foreground text-sm">–</span>
              <Input type="date" value={toDate} onChange={(e) => setToDate(e.target.value)} className="w-[150px]" />
            </div>
            {hasFilters && (
              <Button variant="outline" onClick={clear} className="gap-1">
                <X className="h-4 w-4" /> Clear
              </Button>
            )}
          </div>
          {scoped && (
            <p className="text-sm text-muted-foreground pt-2">
              Showing only:{" "}
              {scope.contract_id && <>one contract ({scope.contract_id}) </>}
              {scope.dispute_id && <>one dispute ({scope.dispute_id}) </>}
              {scope.user_id && <>one user ({scope.user_id}) </>}
            </p>
          )}
        </CardHeader>
        <CardContent className="p-0">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-8"></TableHead>
                <TableHead className="w-[170px]">Time</TableHead>
                <TableHead className="w-[110px]">Type</TableHead>
                <TableHead>What happened</TableHead>
                <TableHead>Done by</TableHead>
                <TableHead>Against</TableHead>
                <TableHead className="text-right">Amount</TableHead>
                <TableHead>Payment</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {loading ? (
                Array.from({ length: 8 }).map((_, i) => (
                  <TableRow key={i}>
                    {Array.from({ length: 8 }).map((_, j) => (
                      <TableCell key={j}><Skeleton className="h-4 w-full" /></TableCell>
                    ))}
                  </TableRow>
                ))
              ) : rows.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={8} className="text-center text-muted-foreground py-12">
                    <ShieldCheck className="mx-auto mb-2 h-6 w-6" />
                    No log entries match. Entries appear here from the moment this feature went live.
                  </TableCell>
                </TableRow>
              ) : (
                rows.map((e) => {
                  const t = when(e.created_at);
                  const isOpen = open === e.id;
                  return (
                    <Fragment key={e.id}>
                      <TableRow className="cursor-pointer hover:bg-muted/50 align-top" onClick={() => setOpen(isOpen ? null : e.id)}>
                        <TableCell>
                          {isOpen ? <ChevronDown className="h-4 w-4" /> : <ChevronRight className="h-4 w-4" />}
                        </TableCell>
                        <TableCell className="text-sm whitespace-nowrap" title={t.utc}>
                          {t.local}
                        </TableCell>
                        <TableCell>
                          <span className={`inline-flex rounded-full px-2 py-0.5 text-xs font-medium ${CATEGORY_STYLE[e.category] ?? CATEGORY_STYLE.other}`}>
                            {CATEGORY_LABEL[e.category] ?? e.category}
                          </span>
                        </TableCell>
                        <TableCell className="text-sm max-w-[420px]">
                          <p>{e.summary}</p>
                          {e.contract_title && (
                            <p className="text-xs text-muted-foreground mt-0.5">Job: {e.contract_title}</p>
                          )}
                        </TableCell>
                        <TableCell className="text-sm">
                          {e.actor_name || "—"}
                          <Role role={e.actor_role} />
                        </TableCell>
                        <TableCell className="text-sm">
                          {e.against_name ? <>{e.against_name}<Role role={e.against_role} /></> : "—"}
                        </TableCell>
                        <TableCell className="text-right text-sm font-medium whitespace-nowrap">
                          {money(e.amount, e.currency)}
                        </TableCell>
                        <TableCell>
                          {e.payment_status ? (
                            <Badge variant="outline">{PAYMENT_STATUS_LABEL[e.payment_status] ?? e.payment_status}</Badge>
                          ) : "—"}
                        </TableCell>
                      </TableRow>
                      {isOpen && (
                        <TableRow>
                          <TableCell colSpan={8} className="p-0">
                            <Details e={e} onFilter={(f) => { setScope(f); setOpen(null); }} />
                          </TableCell>
                        </TableRow>
                      )}
                    </Fragment>
                  );
                })
              )}
            </TableBody>
          </Table>
          {!loading && (
            <DataPagination
              total={total}
              page={page}
              pageSize={pageSize}
              onPageChange={setPage}
              onPageSizeChange={setPageSize}
            />
          )}
        </CardContent>
      </Card>
    </div>
  );
}
