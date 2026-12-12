import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CircleCheck } from "lucide-react";
import { type RefObject, useEffect, useId, useRef, useState } from "react";
import { ApiError, api, data, type Schemas } from "@/api/client";
import { Notice } from "@/components/notice";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogPopup,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { sentTo } from "@/lib/telegram-login";

type Step = Schemas["TelegramLoginStep"];
type Account = Schemas["TelegramLoginAccount"];

const path = (account: string) => ({ params: { path: { account } } });

/** TelegramLoginDialog logs a Telegram account in with the settings given,
 * saved or not: the phone number, the code Telegram sends, and the two-step
 * verification password when the account has one. What is typed leaves with
 * the dialog, and closing it before the login is done drops the login. */
export function TelegramLoginDialog({
  account,
  settings,
  open,
  onOpenChange,
  onDone,
  finalFocus,
}: {
  account: string;
  settings: Account;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** onDone gets the account logged in, as First Last (@username, id N). */
  onDone?: (as: string) => void;
  finalFocus?: RefObject<HTMLElement | null>;
}) {
  // Whether the server holds a login of the account under way, to drop on close.
  const underWay = useRef(false);
  return (
    <Dialog
      open={open}
      onOpenChange={(to) => {
        if (!to && underWay.current) {
          underWay.current = false;
          void api.DELETE("/api/system/accounts/telegram/{account}/login", path(account));
        }
        onOpenChange(to);
      }}
    >
      <DialogPopup className="sm:max-w-md" finalFocus={finalFocus}>
        {/* The form lives only while the dialog is open, and what was typed with it. */}
        {open && (
          <LoginForm
            account={account}
            settings={settings}
            onStep={(step) => {
              underWay.current = step.step !== "done";
              if (step.step === "done") onDone?.(step.as ?? "");
            }}
          />
        )}
      </DialogPopup>
    </Dialog>
  );
}

const fields = {
  phone: {
    label: "Phone number",
    type: "tel",
    placeholder: "+81 90 1234 5678",
    autoComplete: "off",
    inputMode: "tel",
    submit: "Send code",
  },
  code: {
    label: "Code",
    type: "text",
    placeholder: "",
    autoComplete: "one-time-code",
    inputMode: "numeric",
    submit: "Log in",
  },
  password: {
    label: "Password",
    type: "password",
    placeholder: "",
    autoComplete: "off",
    inputMode: "text",
    submit: "Log in",
  },
} as const;

function LoginForm({
  account,
  settings,
  onStep,
}: {
  account: string;
  settings: Account;
  onStep: (step: Step) => void;
}) {
  const id = useId();
  const queryClient = useQueryClient();
  const [step, setStep] = useState<Step>();
  const [value, setValue] = useState("");
  const [attempted, setAttempted] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  const reached = (out: Step) => {
    setStep(out);
    setValue("");
    setAttempted(false);
    onStep(out);
    void queryClient.invalidateQueries({ queryKey: ["events"] });
  };
  const start = useMutation({
    // The dialog shows why a step failed.
    meta: { quiet: true },
    mutationFn: () =>
      data(api.POST("/api/system/accounts/telegram/{account}/login", { ...path(account), body: settings })),
    onSuccess: reached,
  });
  const take = useMutation({
    meta: { quiet: true },
    // What was typed does not outlive the dialog.
    gcTime: 0,
    mutationFn: (at: Step["step"]) => {
      const where = path(account);
      switch (at) {
        case "phone":
          return data(
            api.POST("/api/system/accounts/telegram/{account}/login/phone", { ...where, body: { phone: value } }),
          );
        case "code":
          return data(
            api.POST("/api/system/accounts/telegram/{account}/login/code", { ...where, body: { code: value } }),
          );
        default:
          return data(
            api.POST("/api/system/accounts/telegram/{account}/login/password", { ...where, body: { password: value } }),
          );
      }
    },
    onSuccess: reached,
  });
  const begin = () => {
    take.reset();
    start.mutate();
  };
  // StrictMode runs effects twice; the login starts once.
  const begun = useRef(false);
  useEffect(() => {
    if (begun.current) return;
    begun.current = true;
    start.mutate();
  }, [start]);
  useEffect(() => {
    if (step && step.step !== "done") input.current?.focus();
  }, [step]);

  const at = step?.step;
  const field = at && at !== "done" ? fields[at] : undefined;
  // Telegram's refusal of what was typed is said at the field; anything else above it.
  const refused =
    take.error instanceof ApiError && take.error.status === 422 ? take.error.problem?.errors?.[0] : undefined;
  const refusal = refused?.location === at ? refused?.message : undefined;
  const failure = start.error ?? (take.error && !refusal ? take.error : null);
  const fieldError = attempted && !value.trim() ? "Required" : refusal;

  return (
    <form
      noValidate
      className="contents"
      onSubmit={(e) => {
        e.preventDefault();
        // Inside a settings form, this is not that form's submit.
        e.stopPropagation();
        if (!at || at === "done") return;
        setAttempted(true);
        if (!value.trim()) {
          input.current?.focus();
          return;
        }
        take.mutate(at);
      }}
    >
      <DialogHeader>
        <DialogTitle className="wrap-anywhere pe-8 leading-tight">
          Log in <span className="font-mono text-lg">{account}</span>
        </DialogTitle>
        <DialogDescription>
          {at === "done"
            ? "The session file is in place: the bot runs this account from its next start."
            : "The bot logs in to Telegram as this account. What you type here goes to Telegram through the bot, and is neither stored nor recorded."}
        </DialogDescription>
      </DialogHeader>
      <DialogPanel className="flex flex-col gap-4">
        {failure && (
          <Notice
            id={`${id}-failure`}
            role="alert"
            title={start.error ? "The login could not start" : "This step failed"}
          >
            <p className="mt-0.5">{failure.message}</p>
          </Notice>
        )}
        {!step && start.isPending && (
          <div role="status" className="surface-inset flex items-center gap-2.5 rounded-xl px-3.5 py-3 text-sm">
            <Spinner className="size-4 flex-none" role="presentation" aria-label={undefined} aria-hidden />
            <span className="font-medium">Connecting to Telegram</span>
          </div>
        )}
        {at === "done" && (
          <div role="status" className="surface-inset flex items-start gap-2.5 rounded-xl px-3.5 py-3 text-sm">
            <CircleCheck className="mt-0.5 size-4 flex-none text-success-foreground" aria-hidden />
            <div className="min-w-0 flex-1 text-muted-foreground">
              <div className="font-medium text-foreground">Logged in</div>
              <p className="wrap-anywhere mt-0.5">{step?.as}</p>
            </div>
          </div>
        )}
        {field && (
          <div className="flex flex-col gap-1.5">
            {at === "code" && <p className="text-sm">{sentTo(step?.via)}</p>}
            {at === "password" && <p className="text-sm">The account has two-step verification.</p>}
            <label htmlFor={`${id}-value`} className="mt-1 font-medium text-sm">
              {field.label}
            </label>
            <Input
              ref={input}
              id={`${id}-value`}
              type={field.type}
              inputMode={field.inputMode}
              className={at === "password" ? undefined : "tabular"}
              value={value}
              placeholder={field.placeholder || undefined}
              maxLength={at === "code" && step?.length ? step.length : undefined}
              autoComplete={field.autoComplete}
              spellCheck={false}
              aria-required
              aria-invalid={fieldError ? true : undefined}
              aria-describedby={`${id}-note`}
              onChange={(e) => setValue(e.target.value)}
            />
            <p
              id={`${id}-note`}
              className={fieldError ? "text-destructive-foreground text-xs" : "text-muted-foreground text-xs"}
            >
              {fieldError ??
                (at === "phone"
                  ? "In international format, with the country code."
                  : at === "code"
                    ? step?.length
                      ? `${step.length} digits.`
                      : "As Telegram sent it."
                    : step?.hint
                      ? `Hint: ${step.hint}`
                      : "It has no hint.")}
            </p>
          </div>
        )}
      </DialogPanel>
      <DialogFooter>
        {at === "done" ? (
          <DialogClose render={<Button />}>Done</DialogClose>
        ) : (
          <>
            {(at === "code" || at === "password") && (
              // A code that expired, or went to the wrong number, needs the login started again.
              <Button variant="ghost" className="sm:me-auto" disabled={take.isPending} onClick={begin}>
                Start over
              </Button>
            )}
            <DialogClose render={<Button variant="ghost" />}>Cancel</DialogClose>
            {start.error ? (
              <Button loading={start.isPending} onClick={begin}>
                Try again
              </Button>
            ) : (
              <Button type="submit" loading={take.isPending || start.isPending} disabled={!field}>
                {field?.submit ?? "Send code"}
              </Button>
            )}
          </>
        )}
      </DialogFooter>
    </form>
  );
}
