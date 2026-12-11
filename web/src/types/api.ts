// API response types (formerly in src/lib/db.ts and server libs). The Go server returns these shapes.

import type { Severity } from "./review";

export interface FailedReviewsData {
  reviews: FailedReviewRow[];
  totalFailed: number;
  totalReviews: number;
  failureRate: number;
  commonErrors: { error: string; count: number }[];
}

export interface FailedReviewRow {
  id: string;
  userName: string;
  userEmail: string;
  fileName: string | null;
  provider: string;
  errorMessage: string | null;
  retryCount: number;
  createdAt: string;
}

export interface AnalyticsData {
  totalReviews: number;
  byStatus: { status: string; count: number }[];
  byProvider: { provider: string; count: number }[];
  daily: { day: string; count: number }[];
  severityAvg: { severity: string; avgCount: number }[];
  topCategories: { category: string; count: number }[];
  topUsers: { userId: string; userName: string; userEmail: string; count: number }[];
}

export interface CheckGroupMetrics {
  checkGroup: string;
  avgDurationMs: number;
  avgPromptTokens: number;
  avgCompletionTokens: number;
  avgReasoningTokens: number;
  totalRuns: number;
  errorCount: number;
  failureRate: number;
}

export interface SupervisorOverview {
  totalReviews: number;
  avgFindingsPerReview: number;
  mostCommonSeverity: string | null;
  reviewsNeedingAttention: number;
  severityDistribution: { severity: string; count: number }[];
}

export interface StudentGroup {
  userId: string;
  userEmail: string;
  userName: string;
  reviewCount: number;
  lastReviewDate: string;
  avgFindings: number;
  reviews: StudentReviewSummary[];
}

export interface StudentReviewSummary {
  id: string;
  fileName: string | null;
  status: string;
  provider: string;
  reviewMode: string;
  createdAt: string;
  findingCount: number;
  overallAssessment: string | null;
}

export interface SeverityWeightRow {
  id: string;
  severity: string;
  weight: number;
  color: string;
  label: string;
  updatedAt: string;
}

export interface CheckGroupOrderRow {
  checkGroup: string;
  displayOrder: number;
  updatedAt: string;
}

// --- roles ---
export type AppRole = "admin" | "phd" | "student";
export const APP_ROLES: AppRole[] = ["admin", "phd", "student"];
export const ROLE_HIERARCHY: Record<AppRole, number> = { admin: 3, phd: 2, student: 1 };

export type PreflightSeverity = "warning" | "info";

export interface PreflightWarning {
  id: string;
  severity: PreflightSeverity;
  message: string;
  suggestion: string;
}

export interface SeverityCounts {
  critical: number;
  major: number;
  minor: number;
  suggestion: number;
}

export interface IssueComparison {
  title: string;
  severity: Severity;
  category: string;
}

export interface ImprovementSummary {
  /** Severity breakdown of the previous review */
  previousCounts: SeverityCounts;
  /** Severity breakdown of the current review */
  currentCounts: SeverityCounts;
  /** Total findings in the previous review */
  previousTotal: number;
  /** Total findings in the current review */
  currentTotal: number;
  /** Issues present in the previous review but not in the current one (fixed) */
  fixed: IssueComparison[];
  /** Issues present in the current review but not in the previous one (new) */
  newIssues: IssueComparison[];
  /** Issues present in both reviews (persistent) */
  persistent: IssueComparison[];
  /** Overall improvement score: 0-100 (higher is better). Based on weighted severity reduction. */
  improvementScore: number;
  /** Previous review date (ISO string) */
  previousDate: string;
  /** Previous review ID */
  previousReviewId: string;
}

// Score trends (admin dashboard), same shape as GET /api/admin/score-trends.
export interface ScoreTrendPoint {
  reviewId: string;
  fileName: string | null;
  date: string;
  qualityScore: number;
  findingCount: number;
  overallAssessment: string | null;
}

export interface ScoreTrendStudent {
  userId: string;
  userName: string;
  userEmail: string;
  reviewCount: number;
  avgScore: number;
  latestScore: number;
  trend: "improving" | "declining" | "stable";
  improvementRate: number; // score change per review (positive = improving)
  lastReviewDate: string;
  points: ScoreTrendPoint[];
}

export interface ScoreTrendsSummary {
  totalStudents: number;
  avgImprovementRate: number;
  bestImprover: { userId: string; userName: string; improvementRate: number } | null;
  worstTrending: { userId: string; userName: string; improvementRate: number } | null;
  improvingCount: number;
  decliningCount: number;
  stableCount: number;
}
