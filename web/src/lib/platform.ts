/** Version of the warning text; must equal the server's PlatformAckVersion. */
export const PLATFORM_ACK_VERSION = 1;

export interface PlatformConfirmation {
  ackTerms: boolean;
  ackRights: boolean;
  typedSlug: string;
  slug: string;
  password: string;
}

/**
 * The "Enable platform downloads" button stays disabled until both
 * checkboxes are ticked, the exact project slug is typed and the password
 * (step-up) is entered.
 */
export function canEnablePlatform(c: PlatformConfirmation): boolean {
  return c.ackTerms && c.ackRights && c.typedSlug.trim() === c.slug && c.slug !== "" && c.password.length > 0;
}
