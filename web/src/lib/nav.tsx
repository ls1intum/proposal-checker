import { forwardRef } from "react";
import type { AnchorHTMLAttributes } from "react";
import { Link as RouterLink, useNavigate, useSearchParams as useRRSearchParams } from "react-router";

type LinkProps = Omit<AnchorHTMLAttributes<HTMLAnchorElement>, "href"> & { href: string; prefetch?: boolean };

/** Link with the href prop of next/link, rendered by React Router. */
export const Link = forwardRef<HTMLAnchorElement, LinkProps>(function Link({ href, prefetch: _prefetch, ...rest }, ref) {
  return <RouterLink ref={ref} to={href} {...rest} />;
});

/** Subset of the next/navigation router used by the app. */
export function useRouter() {
  const navigate = useNavigate();
  return {
    push: (to: string) => navigate(to),
    replace: (to: string) => navigate(to, { replace: true }),
    back: () => navigate(-1),
    refresh: () => {},
  };
}

/** Read-only search params, like next/navigation. */
export function useSearchParams(): URLSearchParams {
  return useRRSearchParams()[0];
}
