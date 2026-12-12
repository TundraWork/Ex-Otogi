import { useQuery } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import { CircleCheck, LogIn } from "lucide-react";
import { Fragment, useState } from "react";
import { Notice } from "@/components/notice";
import { settingsSearch } from "@/components/settings/settings-card";
import { SectionPage } from "@/components/settings/settings-page";
import { TelegramLoginDialog } from "@/components/telegram-login-dialog";
import { Button } from "@/components/ui/button";
import { added } from "@/lib/accounts";
import { accountsPage } from "@/lib/settings";
import { loginSettings, notRunning } from "@/lib/telegram-login";
import { settingsQuery } from "@/queries/modules";
import { statusQuery } from "@/queries/status";

const mono = "font-mono text-[13px]";
const list = new Intl.ListFormat("en");

export const Route = createFileRoute("/_app/settings/accounts")({
  validateSearch: settingsSearch,
  loader: ({ context }) => void context.queryClient.prefetchQuery(settingsQuery({ section: accountsPage.section })),
  head: () => ({ meta: [{ title: "Accounts · otogi" }] }),
  component: () => (
    <SectionPage
      page={accountsPage}
      about={
        <>
          The platform accounts the bot runs as. A saved change applies on restart. An account's name cannot be changed
          once saved: its login, chats, and what modules keep for it are under that name. A new Telegram account is
          logged in here before the restart, or with <span className={mono}>otogi login</span> and its name on the
          server. A wrong credential, or a Telegram account not logged in, is found only when the bot starts, and then
          keeps it from starting: the way back is <span className={mono}>otogi settings revert system:accounts</span>,
          run on the server.
        </>
      }
      above={<NotRunning />}
      review={(was, now) => {
        const telegram = added(was, now, "telegram");
        return (
          telegram.length > 0 && (
            <Notice tone="warning" title="Log in before restarting">
              <p className="mt-0.5">
                <Names names={telegram} />{" "}
                {telegram.length === 1 ? "is a new Telegram account" : "are new Telegram accounts"}. A Telegram account
                that is not logged in keeps the bot, and this panel with it, from starting; the way back is then{" "}
                <span className={mono}>otogi settings revert system:accounts</span>.
              </p>
              <Logins accounts={telegram} settings={now} />
            </Notice>
          )
        );
      }}
    />
  ),
});

/** NotRunning lists the saved Telegram accounts the bot does not run, to log
 * them in before the restart that starts them. */
function NotRunning() {
  const { data: saved } = useQuery(settingsQuery({ section: accountsPage.section }));
  const { data: status } = useQuery(statusQuery);
  if (!saved || !status) return null;
  const settings = saved.settings as Record<string, unknown>;
  const names = notRunning(settings, status.drivers);
  if (names.length === 0) return null;
  return (
    <Notice
      tone="warning"
      title={names.length === 1 ? "A Telegram account is not running" : "Telegram accounts are not running"}
    >
      <p className="mt-0.5">
        <Names names={names} /> {names.length === 1 ? "was" : "were"} saved after the bot started, which runs{" "}
        {names.length === 1 ? "it" : "them"} from the next restart. Log {names.length === 1 ? "it" : "them"} in first: a
        Telegram account that is not logged in keeps the whole bot from starting.
      </p>
      <Logins accounts={names} settings={settings} />
    </Notice>
  );
}

/** Names lists account names in a sentence, each as code. */
function Names({ names }: { names: string[] }) {
  return list.formatToParts(names).map((part, i) =>
    part.type === "element" ? (
      <span key={part.value} className={`${mono} text-foreground`}>
        {part.value}
      </span>
    ) : (
      <Fragment key={part.value + String(i)}>{part.value}</Fragment>
    ),
  );
}

/** Logins is a row for each account, to log it in with the settings given. */
function Logins({ accounts, settings }: { accounts: string[]; settings: Record<string, unknown> }) {
  const [as, setAs] = useState<Record<string, string>>({});
  const [open, setOpen] = useState<string>();
  return (
    <ul className="mt-2.5 flex flex-col divide-y divide-warning/20 rounded-lg border border-warning/24 bg-background">
      {accounts.map((name) => {
        const login = loginSettings(settings, name);
        return (
          <li key={name} className="flex min-h-11 items-center gap-3 px-3 py-1.5">
            <span className={`${mono} min-w-0 flex-none text-foreground`}>{name}</span>
            {as[name] ? (
              <span className="flex min-w-0 flex-1 items-start justify-end gap-1.5 text-xs">
                <CircleCheck className="mt-px size-3.5 flex-none text-success-foreground" aria-hidden />
                <span className="wrap-anywhere min-w-0">Logged in as {as[name]}</span>
              </span>
            ) : (
              <Button variant="outline" size="sm" className="ms-auto" disabled={!login} onClick={() => setOpen(name)}>
                <LogIn /> Log in…
              </Button>
            )}
            {login && (
              <TelegramLoginDialog
                account={name}
                settings={login}
                open={open === name}
                onOpenChange={(to) => setOpen(to ? name : undefined)}
                onDone={(who) => setAs((was) => ({ ...was, [name]: who }))}
              />
            )}
          </li>
        );
      })}
    </ul>
  );
}
