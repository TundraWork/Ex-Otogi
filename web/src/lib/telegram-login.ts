// The Telegram login the panel takes step by step: phone number, code, and
// the two-step verification password.

const via: Record<string, string> = {
  app: "Telegram sent it to the account's Telegram app, on a device already logged in.",
  sms: "Telegram sent it by SMS.",
  call: "Telegram is calling the number to read it out.",
  flash_call: "Telegram is calling the number: the code is in the number that calls.",
  missed_call: "Telegram is calling the number: the code is the last digits of the number that calls.",
  email: "Telegram sent it to the account's login email.",
  fragment: "Telegram sent it to the number on Fragment.",
  firebase: "Telegram sent it by SMS.",
};

/** sentTo says where Telegram sent the code; a way the panel does not know
 * gets a sentence that names none. */
export function sentTo(way?: string): string {
  return (way && via[way]) || "Telegram sent the code.";
}

/** notRunning is the saved Telegram accounts the bot does not run, by name,
 * from the Accounts settings and the drivers /api/status lists. */
export function notRunning(saved: Record<string, unknown>, drivers: { platform: string; account: string }[]): string[] {
  const accounts = Array.isArray(saved.telegram) ? saved.telegram : [];
  return accounts.flatMap((a) =>
    typeof a?.account === "string" &&
    a.account &&
    !drivers.some((d) => d.platform === "telegram" && d.account === a.account)
      ? [a.account]
      : [],
  );
}

/** loginSettings is what a login needs of an account in the Accounts
 * settings, or undefined when they have no account of that name. */
export function loginSettings(
  settings: Record<string, unknown>,
  account: string,
): { app_id: number; app_hash: string; session?: string } | undefined {
  const a = (Array.isArray(settings.telegram) ? settings.telegram : []).find((a) => a?.account === account);
  if (!a) return undefined;
  return {
    app_id: typeof a.app_id === "number" ? a.app_id : 0,
    app_hash: typeof a.app_hash === "string" ? a.app_hash : "",
    ...(typeof a.session === "string" && a.session ? { session: a.session } : {}),
  };
}
