import { useEffect, useState } from "react";
import { Navigate } from "react-router";
import { useSession } from "@/lib/session";
import { ROLE_HIERARCHY } from "@/types/api";
import type { AppRole, AnalyticsData, FailedReviewsData, CheckGroupMetrics, SeverityWeightRow, CheckGroupOrderRow } from "@/types/api";
import type { ProviderType } from "@/types/review";
import { Shield, ArrowLeft, ClipboardList, AlertTriangle, XCircle, FileStack, Activity, Gauge, Download, ListOrdered, Loader2, TrendingUp, Grid3x3 } from "lucide-react";
import { Link } from "@/lib/nav";
import { RoleConfigEditor } from "@/components/admin/role-config-editor";
import { AnalyticsDashboard } from "@/components/admin/analytics-dashboard";
import { FailedReviewsDashboard } from "@/components/admin/failed-reviews-dashboard";
import { ReviewTemplatesEditor } from "@/components/admin/review-templates-editor";
import { CheckMetricsDashboard } from "@/components/admin/check-metrics-dashboard";
import { SeverityConfigEditor } from "@/components/admin/severity-config-editor";
import { AnalyticsExport } from "@/components/admin/analytics-export";
import { CheckGroupOrderEditor } from "@/components/admin/check-group-order-editor";
import { ScoreTrendsDashboard } from "@/components/admin/score-trends-dashboard";
import { ImpactMatrixDashboard } from "@/components/admin/impact-matrix-dashboard";
import { Footer } from "@/components/footer";

interface AdminOverview {
  config: Record<AppRole, ProviderType[]>;
  configUnavailable: boolean;
  analytics: AnalyticsData | null;
  failedReviews: FailedReviewsData | null;
  checkMetrics: CheckGroupMetrics[] | null;
  impactMatrix: Parameters<typeof ImpactMatrixDashboard>[0]["initialData"];
  templates: Parameters<typeof ReviewTemplatesEditor>[0]["initialTemplates"];
  severityWeights: SeverityWeightRow[];
  checkGroupOrder: CheckGroupOrderRow[];
}

/** Admin panel. Data comes from GET /api/admin/overview (was server-rendered before). */
export default function AdminPage() {
  const { data: session, status } = useSession();
  const [data, setData] = useState<AdminOverview | null>(null);
  const [error, setError] = useState(false);
  const isAdmin = !!session?.user?.role && ROLE_HIERARCHY[session.user.role] >= ROLE_HIERARCHY["admin"];

  useEffect(() => {
    if (!isAdmin) return;
    fetch("/api/admin/overview")
      .then((r) => (r.ok ? r.json() : Promise.reject(new Error(String(r.status)))))
      .then(setData)
      .catch(() => setError(true));
  }, [isAdmin]);

  if (status === "loading") return null;
  if (!isAdmin) return <Navigate to="/" replace />;
  if (!data) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-gradient-to-br from-slate-950 via-slate-900 to-slate-950 text-sm text-white/50">
        {error ? "Could not load the admin data." : <Loader2 className="h-6 w-6 animate-spin text-white/30" />}
      </div>
    );
  }
  const { config: configMap, configUnavailable, analytics: analyticsData, failedReviews: failedReviewsData,
    checkMetrics: checkMetricsData, impactMatrix: impactMatrixData, templates: templatesData, severityWeights: severityWeightsData, checkGroupOrder: checkGroupOrderData } = data;

  return (
    <div className="relative min-h-screen bg-gradient-to-br from-slate-950 via-slate-900 to-slate-950">
      <div className="pointer-events-none absolute inset-0 overflow-hidden">
        <div className="absolute -left-40 -top-40 h-80 w-80 rounded-full bg-blue-500/10 blur-3xl" />
        <div className="absolute -bottom-40 -right-40 h-80 w-80 rounded-full bg-purple-500/10 blur-3xl" />
      </div>

      <div className="relative mx-auto w-full max-w-[1200px] px-3 py-4 sm:px-6 sm:py-8">
        {/* Header */}
        <header className="mb-8 flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
          <div className="flex items-center gap-3">
            <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-blue-500/20 backdrop-blur-sm">
              <Shield className="h-5 w-5 text-blue-400" />
            </div>
            <div>
              <h1 className="text-lg font-semibold text-white">Admin Panel</h1>
              <p className="text-xs text-white/40">Analytics &amp; configuration</p>
            </div>
          </div>
          <nav aria-label="Page navigation">
            <Link
              href="/"
              aria-label="Back to Home"
              className="flex items-center gap-1.5 rounded-lg border border-white/10 bg-white/5 px-3 py-1.5 text-xs text-white/60 transition-colors hover:bg-white/10 hover:text-white"
            >
              <ArrowLeft className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">Back to Home</span>
            </Link>
          </nav>
        </header>

        <main id="main-content">
        {/* Analytics Dashboard */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <h2 className="mb-4 text-sm font-medium text-white/60">Review Analytics</h2>
          <AnalyticsDashboard initialData={analyticsData} />

          {/* Export panel */}
          <div className="mt-5 border-t border-white/10 pt-5">
            <div className="mb-3 flex items-center gap-2">
              <Download className="h-4 w-4 text-blue-400" />
              <h3 className="text-xs font-medium text-white/40">Export Analytics Data</h3>
            </div>
            <AnalyticsExport />
          </div>
        </div>

        {/* Student Score Trends */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <TrendingUp className="h-4 w-4 text-blue-400" />
            <h2 className="text-sm font-medium text-white/60">Student Score Trends</h2>
          </div>
          <ScoreTrendsDashboard />
        </div>

        {/* Failed Reviews */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <XCircle className="h-4 w-4 text-red-400" />
            <h2 className="text-sm font-medium text-white/60">Failed Reviews</h2>
          </div>
          <FailedReviewsDashboard initialData={failedReviewsData} />
        </div>

        {/* Check Group Performance */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <Activity className="h-4 w-4 text-blue-400" />
            <h2 className="text-sm font-medium text-white/60">Check Group Performance</h2>
          </div>
          <CheckMetricsDashboard initialData={checkMetricsData} />
        </div>

        {/* Finding Impact Matrix */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <Grid3x3 className="h-4 w-4 text-blue-400" />
            <h2 className="text-sm font-medium text-white/60">Finding Impact Matrix</h2>
          </div>
          <ImpactMatrixDashboard initialData={impactMatrixData} />
        </div>

        {/* Role-Provider Mapping */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <h2 className="mb-4 text-sm font-medium text-white/60">Role-Provider Mapping</h2>
          {configUnavailable && (
            <div className="mb-4 flex items-center gap-2 rounded-lg border border-amber-500/20 bg-amber-500/10 px-3 py-2 text-xs text-amber-400">
              <AlertTriangle className="h-3.5 w-3.5 shrink-0" />
              Provider configuration could not be loaded from the database. Changes may not be saved.
            </div>
          )}
          <RoleConfigEditor initialConfig={configMap} />
        </div>

        {/* Severity Weights */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <Gauge className="h-4 w-4 text-blue-400" />
            <h2 className="text-sm font-medium text-white/60">Severity Weights &amp; Scoring</h2>
          </div>
          <SeverityConfigEditor initialWeights={severityWeightsData} />
        </div>

        {/* Check Group Display Order */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <ListOrdered className="h-4 w-4 text-blue-400" />
            <h2 className="text-sm font-medium text-white/60">Check Group Display Order</h2>
          </div>
          <CheckGroupOrderEditor initialOrder={checkGroupOrderData} />
        </div>

        {/* Review Templates */}
        <div className="mb-8 rounded-2xl border border-white/10 bg-white/5 p-5 backdrop-blur-xl">
          <div className="mb-4 flex items-center gap-2">
            <FileStack className="h-4 w-4 text-blue-400" />
            <h2 className="text-sm font-medium text-white/60">Review Templates</h2>
          </div>
          <ReviewTemplatesEditor initialTemplates={templatesData} />
        </div>

        {/* Reviews link */}
        <Link
          href="/reviews"
          className="flex items-center gap-2 rounded-2xl border border-white/10 bg-white/5 p-5 text-white/60 backdrop-blur-xl transition-colors hover:bg-white/10 hover:text-white"
        >
          <ClipboardList className="h-5 w-5" />
          <span className="text-sm font-medium">View all reviews &rarr;</span>
        </Link>
        </main>
        <Footer />
      </div>
    </div>
  );
}
