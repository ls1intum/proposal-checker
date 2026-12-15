import { Fragment, StrictMode, Suspense, lazy, useEffect, useState } from "react";
import type { ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter, Navigate, Route, Routes, useLocation, useParams } from "react-router";
import "@fontsource-variable/geist";
import "@fontsource-variable/geist-mono";
import "./globals.css";
import { SessionProvider, useSession } from "@/lib/session";
import { ThemeProvider } from "@/components/theme-provider";
import { TooltipProvider } from "@/components/ui/tooltip";
import Home from "@/pages/home";

const Review = lazy(() => import("@/pages/review"));
const Reviews = lazy(() => import("@/pages/reviews"));
const Compare = lazy(() => import("@/pages/compare"));
const Shared = lazy(() => import("@/pages/shared"));
const Admin = lazy(() => import("@/pages/admin"));
const Supervisor = lazy(() => import("@/pages/supervisor"));
const Guidelines = lazy(() => import("@/pages/guidelines"));
const Privacy = lazy(() => import("@/pages/privacy"));

/** Pages that needed a login before (Next middleware): send guests to the start page. */
function RequireAuth({ children }: { children: ReactNode }) {
  const { data, status } = useSession();
  const location = useLocation();
  if (status === "loading") return null;
  if (!data?.user?.role || data.error) {
    const callbackUrl = encodeURIComponent(location.pathname + location.search);
    return <Navigate to={`/?callbackUrl=${callbackUrl}`} replace />;
  }
  return <>{children}</>;
}

/**
 * Remount a page when its URL parameter changes (/review/a -> /review/b), like
 * the former Next.js pages did. Otherwise the page keeps the old review's state.
 */
function KeyedByParams({ children }: { children: ReactNode }) {
  const params = useParams();
  return <Fragment key={JSON.stringify(params)}>{children}</Fragment>;
}

/**
 * Remount every page when another account signs in (for example in a second
 * tab), so no page keeps data, requests or streams of the previous user.
 */
function UserBoundary({ children }: { children: ReactNode }) {
  const { data, status } = useSession();
  const user = status === "authenticated" && data?.user ? `${data.user.id}:${data.user.role}` : null;
  const [last, setLast] = useState<string | null>(null);
  const [generation, setGeneration] = useState(0);
  if (user !== null && user !== last) {
    if (last !== null) setGeneration((g) => g + 1);
    setLast(user);
  }
  return <Fragment key={generation}>{children}</Fragment>;
}

function Title() {
  const location = useLocation();
  useEffect(() => {
    if (!["/guidelines", "/privacy"].includes(location.pathname)) {
      document.title = "Proposal Checker";
    }
  }, [location.pathname]);
  return null;
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter>
      <SessionProvider>
        <ThemeProvider>
          <TooltipProvider>
            <Title />
            <UserBoundary>
            <Suspense fallback={null}>
              <Routes>
                <Route path="/" element={<Home />} />
                <Route path="/guidelines" element={<Guidelines />} />
                <Route path="/privacy" element={<Privacy />} />
                <Route path="/review/:id" element={<RequireAuth><KeyedByParams><Review /></KeyedByParams></RequireAuth>} />
                <Route path="/reviews" element={<RequireAuth><Reviews /></RequireAuth>} />
                <Route path="/reviews/compare" element={<RequireAuth><Compare /></RequireAuth>} />
                <Route path="/shared/:token" element={<RequireAuth><KeyedByParams><Shared /></KeyedByParams></RequireAuth>} />
                <Route path="/admin" element={<RequireAuth><Admin /></RequireAuth>} />
                <Route path="/supervisor" element={<RequireAuth><Supervisor /></RequireAuth>} />
                <Route path="*" element={<Navigate to="/" replace />} />
              </Routes>
            </Suspense>
            </UserBoundary>
          </TooltipProvider>
        </ThemeProvider>
      </SessionProvider>
    </BrowserRouter>
  </StrictMode>,
);
