import { useEffect } from "react";
import { PrivacyContent } from "@/components/privacy-content";
import { useSession } from "@/lib/session";

export default function PrivacyPage() {
  const { data: session } = useSession();
  useEffect(() => {
    document.title = "Datenschutzerklärung / Privacy Policy - Proposal Checker";
  }, []);
  return <PrivacyContent isAuthenticated={!!session?.user?.id} />;
}
