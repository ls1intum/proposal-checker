import { createContext, useCallback, useContext, useEffect, useState } from "react";
import type { ReactNode } from "react";
import type { AppRole } from "@/types/api";

/** Session as returned by GET /api/auth/session (same shape as before with next-auth). */
export interface Session {
  user: { id: string; name?: string | null; email?: string | null; role: AppRole };
  expires: string;
  devMode?: boolean;
  error?: string;
}

type Status = "loading" | "authenticated" | "unauthenticated";

interface SessionState {
  data: Session | null;
  status: Status;
  refresh: () => Promise<void>;
}

const SessionContext = createContext<SessionState>({ data: null, status: "loading", refresh: async () => {} });

export function SessionProvider({ children }: { children: ReactNode }) {
  const [data, setData] = useState<Session | null>(null);
  const [status, setStatus] = useState<Status>("loading");

  const refresh = useCallback(async () => {
    try {
      const res = await fetch("/api/auth/session", { credentials: "same-origin" });
      const body = res.ok ? await res.json() : null;
      if (body?.user) {
        setData(body as Session);
        setStatus("authenticated");
      } else {
        setData(null);
        setStatus("unauthenticated");
      }
    } catch {
      setData(null);
      setStatus("unauthenticated");
    }
  }, []);

  useEffect(() => {
    void refresh();
    const onFocus = () => void refresh();
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [refresh]);

  return <SessionContext.Provider value={{ data, status, refresh }}>{children}</SessionContext.Provider>;
}

export function useSession() {
  return useContext(SessionContext);
}

/** Start a login. "keycloak" redirects to the SSO login; "dev-login" uses a local test account. */
export function signIn(provider?: string, opts: { redirectTo?: string; userId?: string } = {}) {
  const callbackUrl = opts.redirectTo ?? window.location.pathname + window.location.search;
  const q = new URLSearchParams({ callbackUrl });
  if (provider === "dev-login") {
    q.set("user", opts.userId ?? "");
    window.location.href = `/api/auth/dev-login?${q}`;
    return;
  }
  window.location.href = `/api/auth/signin?${q}`;
}
