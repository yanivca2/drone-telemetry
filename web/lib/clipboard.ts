import { toast } from "sonner";

/**
 * Copies text to the clipboard and says so in a toast; says so too when the
 * browser refuses (no clipboard permission, or an insecure page).
 */
export async function copyText(text: string, what: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    toast(`${what} copied`);
    return true;
  } catch {
    toast.error(`Could not copy the ${what.toLowerCase()}`);
    return false;
  }
}
