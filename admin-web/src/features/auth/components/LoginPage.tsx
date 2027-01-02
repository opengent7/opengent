import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  type ComponentProps,
  type FormEvent,
  type KeyboardEvent,
  useEffect,
  useRef,
  useState,
} from "react";
import { useTranslation } from "react-i18next";

import { api } from "~/api/client";
import { isApiError } from "~/api/errors";
import { ErrorAlert } from "~/components/ErrorAlert";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "~/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "~/components/ui/field";
import { Spinner } from "~/components/ui/spinner";
import { toast } from "~/components/ui/toast";
import { signupOptionsQuery } from "~/features/auth/api";
import { AuthLayout } from "~/features/auth/components/AuthLayout";
import { signIn, startSSOLogin } from "~/features/auth/session";
import { ssoErrorMessageKey } from "~/features/auth/ssoError";
import { safeOIDCReturnTo } from "~/features/auth/ssoRedirect";
import { cn } from "~/lib/utils";

const EMAIL_RE =
  /^(?:[A-Za-z0-9_'+-]+\.)*[A-Za-z0-9_'+-]*[A-Za-z0-9_+-]@(?:[A-Za-z0-9][A-Za-z0-9-]*\.)+[A-Za-z]{2,}$/;

type LoginTab = "password" | "sso";
const LOGIN_TABS: readonly LoginTab[] = ["password", "sso"];

type LoginPageProps = {
  redirectTo: string;
  ssoError?: string;
  ssoTenant?: string;
  ssoReturnTo?: string;
};

type LoginFormProps = { redirectTo: string; autoFocus?: boolean };

function LoginInput({ className, ...props }: ComponentProps<"input">) {
  return (
    <input
      data-slot="input"
      className={cn(
        "h-8 w-full min-w-0 rounded-md border border-input bg-background px-3 py-1 text-sm transition-colors duration-150 outline-none file:inline-flex file:h-6 file:border-0 file:bg-transparent file:text-sm file:font-medium file:text-foreground placeholder:text-muted-foreground hover:border-foreground/25 focus-visible:border-ring focus-visible:ring-2 focus-visible:ring-ring/40 disabled:pointer-events-none disabled:cursor-not-allowed disabled:bg-muted/50 disabled:opacity-60 read-only:bg-muted/40 read-only:text-muted-foreground aria-invalid:border-destructive aria-invalid:ring-2 aria-invalid:ring-destructive/20 dark:bg-input/20 dark:hover:border-foreground/30 dark:aria-invalid:border-destructive/50 dark:aria-invalid:ring-destructive/40",
        className,
      )}
      {...props}
    />
  );
}

export function LoginPage({ redirectTo, ssoError, ssoTenant, ssoReturnTo }: LoginPageProps) {
  const { t } = useTranslation("auth");
  const signup = useQuery(signupOptionsQuery());
  const autoSSORef = useRef(false);
  const [activeTab, setActiveTab] = useState<LoginTab>("password");
  const [hasSwitchedTab, setHasSwitchedTab] = useState(false);
  const tabRefs = useRef<Record<LoginTab, HTMLButtonElement | null>>({
    password: null,
    sso: null,
  });

  useEffect(() => {
    if (!ssoTenant || autoSSORef.current) return;
    autoSSORef.current = true;
    const targetReturn = ssoReturnTo ? safeOIDCReturnTo(ssoReturnTo) : `/admin${redirectTo}`;
    void startSSOLogin(ssoTenant, targetReturn).then((url) => {
      window.location.assign(url);
    });
  }, [redirectTo, ssoReturnTo, ssoTenant]);

  const handleTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>, current: LoginTab) => {
    const idx = LOGIN_TABS.indexOf(current);
    let nextIdx = -1;
    if (event.key === "ArrowRight") nextIdx = (idx + 1) % LOGIN_TABS.length;
    else if (event.key === "ArrowLeft") nextIdx = (idx - 1 + LOGIN_TABS.length) % LOGIN_TABS.length;
    else if (event.key === "Home") nextIdx = 0;
    else if (event.key === "End") nextIdx = LOGIN_TABS.length - 1;
    if (nextIdx === -1) return;
    event.preventDefault();
    const nextTab = LOGIN_TABS[nextIdx]!;
    setHasSwitchedTab(true);
    setActiveTab(nextTab);
    tabRefs.current[nextTab]?.focus();
  };

  return (
    <AuthLayout>
      {(product) => (
        <Card>
          <CardHeader>
            <CardTitle id="login-heading">{t("login.title")}</CardTitle>
            <CardDescription>{t("login.description", { product })}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {ssoError ? (
              <Alert variant={ssoError === "verification_required" ? "default" : "destructive"}>
                <AlertDescription>{t(ssoErrorMessageKey(ssoError))}</AlertDescription>
              </Alert>
            ) : null}
            <div data-slot="tabs" data-orientation="horizontal" className="flex flex-col gap-2">
              <div
                role="tablist"
                aria-labelledby="login-heading"
                aria-orientation="horizontal"
                data-slot="tabs-list"
                data-variant="default"
                className="inline-flex h-9 w-full items-center justify-center rounded-lg bg-muted p-[3px] text-muted-foreground"
              >
                {LOGIN_TABS.map((tab) => {
                  const selected = activeTab === tab;
                  return (
                    <button
                      key={tab}
                      ref={(el) => {
                        tabRefs.current[tab] = el;
                      }}
                      id={`login-tab-${tab}`}
                      type="button"
                      role="tab"
                      aria-selected={selected}
                      aria-controls={`login-panel-${tab}`}
                      tabIndex={selected ? 0 : -1}
                      data-slot="tabs-trigger"
                      data-active={selected ? "" : undefined}
                      onClick={() => {
                        setHasSwitchedTab(true);
                        setActiveTab(tab);
                      }}
                      onKeyDown={(e) => handleTabKeyDown(e, tab)}
                      className="relative inline-flex h-[calc(100%-1px)] flex-1 items-center justify-center gap-1.5 rounded-md border border-transparent px-2.5 py-0.5 text-sm font-medium whitespace-nowrap text-muted-foreground transition-all hover:text-foreground focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-1 focus-visible:outline-ring data-active:bg-background data-active:text-foreground dark:hover:text-foreground dark:data-active:border-input dark:data-active:bg-input/30 dark:data-active:text-foreground"
                    >
                      {t(tab === "password" ? "login.password_tab" : "login.sso_tab")}
                    </button>
                  );
                })}
              </div>
              <div
                id="login-panel-password"
                role="tabpanel"
                aria-labelledby="login-tab-password"
                hidden={activeTab !== "password"}
                data-slot="tabs-content"
                className="flex-1 pt-4 text-sm outline-none"
              >
                {activeTab === "password" ? (
                  <PasswordForm redirectTo={redirectTo} autoFocus={!hasSwitchedTab} />
                ) : null}
              </div>
              <div
                id="login-panel-sso"
                role="tabpanel"
                aria-labelledby="login-tab-sso"
                hidden={activeTab !== "sso"}
                data-slot="tabs-content"
                className="flex-1 pt-4 text-sm outline-none"
              >
                {activeTab === "sso" ? <SSOForm redirectTo={redirectTo} /> : null}
              </div>
            </div>
            {signup.data && signup.data.mode !== "disabled" ? (
              <Button variant="link" nativeButton={false} render={<Link to="/signup" />}>
                {t("signup.title")}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </AuthLayout>
  );
}

async function runPasswordSignIn(args: {
  email: string;
  password: string;
  redirectTo: string;
  unconfirmedLogoutTitle: string;
  navigate: ReturnType<typeof useNavigate>;
  setError: (err: unknown) => void;
  setIsSubmitting: (submitting: boolean) => void;
}): Promise<void> {
  try {
    const { mustChangePassword, unconfirmedPreviousLogout } = await signIn(
      args.email,
      args.password,
    );
    if (unconfirmedPreviousLogout) {
      toast.add({
        type: "warning",
        title: args.unconfirmedLogoutTitle,
      });
    }
    if (mustChangePassword) {
      await args.navigate({
        to: "/change-password",
        search: args.redirectTo !== "/" ? { redirect: args.redirectTo } : {},
      });
    } else {
      await args.navigate({ to: args.redirectTo });
    }
  } catch (err) {
    if (err instanceof Error && err.name === "StaleAuthAttemptError") return;
    args.setError(err);
  } finally {
    args.setIsSubmitting(false);
  }
}

async function runSSOSignIn(args: {
  input: string;
  redirectTo: string;
  setNotFound: (v: boolean) => void;
  setError: (err: unknown) => void;
  setIsSubmitting: (submitting: boolean) => void;
}): Promise<void> {
  try {
    if (args.input.includes("@")) {
      try {
        const route = await api.auth.getSSORoute({ query: { email: args.input } });
        const url = await startSSOLogin(route.tenant_slug, `/admin${args.redirectTo}`);
        window.location.assign(url);
      } catch (err) {
        if (isApiError(err, "NOT_FOUND")) {
          args.setNotFound(true);
        } else {
          args.setError(err);
        }
      }
      return;
    }
    const url = await startSSOLogin(args.input, `/admin${args.redirectTo}`);
    window.location.assign(url);
  } finally {
    args.setIsSubmitting(false);
  }
}

function PasswordForm({ redirectTo, autoFocus = true }: LoginFormProps) {
  const { t } = useTranslation("auth");
  const navigate = useNavigate();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [fieldErrors, setFieldErrors] = useState<{
    email?: { message: string };
    password?: { message: string };
  }>({});
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const onSubmit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const next: { email?: { message: string }; password?: { message: string } } = {};
    if (!EMAIL_RE.test(email)) next.email = { message: t("validation.email") };
    if (password.length < 1) next.password = { message: t("validation.required") };
    if (next.email || next.password) {
      setFieldErrors(next);
      return;
    }
    setFieldErrors({});
    setError(null);
    setIsSubmitting(true);
    await runPasswordSignIn({
      email: email.trim(),
      password,
      redirectTo,
      unconfirmedLogoutTitle: t("login.previous_session_unconfirmed"),
      navigate,
      setError,
      setIsSubmitting,
    });
  };

  const requiredTenant =
    isApiError(error, "SSO_REQUIRED") && typeof error.details?.tenant_slug === "string"
      ? error.details.tenant_slug
      : undefined;
  return (
    <form onSubmit={(e) => void onSubmit(e)} noValidate>
      <FieldGroup>
        {requiredTenant ? (
          <Alert>
            <AlertDescription>
              {t("login.sso_required", { tenant: requiredTenant })}
            </AlertDescription>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                void startSSOLogin(requiredTenant, `/admin${redirectTo}`).then((url) => {
                  window.location.assign(url);
                });
              }}
            >
              {t("login.sso_required_button", { tenant: requiredTenant })}
            </Button>
          </Alert>
        ) : error ? (
          <ErrorAlert error={error} />
        ) : null}
        <Field data-invalid={Boolean(fieldErrors.email)}>
          <FieldLabel htmlFor="login-email">{t("login.email")}</FieldLabel>
          <LoginInput
            id="login-email"
            type="email"
            autoComplete="username"
            autoFocus={autoFocus}
            aria-invalid={Boolean(fieldErrors.email)}
            value={email}
            onChange={(e) => {
              setEmail(e.target.value);
              if (fieldErrors.email) setFieldErrors((prev) => ({ ...prev, email: undefined }));
            }}
          />
          <FieldError errors={[fieldErrors.email]} />
        </Field>
        <Field data-invalid={Boolean(fieldErrors.password)}>
          <FieldLabel htmlFor="login-password">{t("login.password")}</FieldLabel>
          <LoginInput
            id="login-password"
            type="password"
            autoComplete="current-password"
            aria-invalid={Boolean(fieldErrors.password)}
            value={password}
            onChange={(e) => {
              setPassword(e.target.value);
              if (fieldErrors.password) {
                setFieldErrors((prev) => ({ ...prev, password: undefined }));
              }
            }}
          />
          <FieldError errors={[fieldErrors.password]} />
        </Field>
        <Button type="submit" size="lg" disabled={isSubmitting}>
          {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
          {t("login.submit")}
        </Button>
      </FieldGroup>
    </form>
  );
}

function SSOForm({ redirectTo }: LoginFormProps) {
  const { t } = useTranslation("auth");
  const [tenant, setTenant] = useState("");
  const [tenantError, setTenantError] = useState<{ message: string } | undefined>(undefined);
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [notFound, setNotFound] = useState(false);

  const onSubmit = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const trimmed = tenant.trim();
    if (trimmed.length < 1) {
      setTenantError({ message: t("validation.slugOrEmail") });
      return;
    }
    setTenantError(undefined);
    setError(null);
    setNotFound(false);
    setIsSubmitting(true);
    await runSSOSignIn({
      input: trimmed,
      redirectTo,
      setNotFound,
      setError,
      setIsSubmitting,
    });
  };

  return (
    <form onSubmit={(e) => void onSubmit(e)} noValidate>
      <FieldGroup>
        {notFound ? (
          <Alert variant="destructive">
            <AlertDescription>{t("login.sso_email_not_found")}</AlertDescription>
          </Alert>
        ) : error ? (
          <ErrorAlert error={error} />
        ) : null}
        <Field data-invalid={Boolean(tenantError)}>
          <FieldLabel htmlFor="login-tenant">{t("login.tenant_or_email")}</FieldLabel>
          <LoginInput
            id="login-tenant"
            autoComplete="username"
            placeholder={t("login.tenant_or_email_placeholder")}
            aria-invalid={Boolean(tenantError)}
            value={tenant}
            onChange={(e) => {
              setTenant(e.target.value);
              if (tenantError) setTenantError(undefined);
            }}
          />
          <FieldDescription>{t("login.sso_description")}</FieldDescription>
          <FieldError errors={[tenantError]} />
        </Field>
        <Button type="submit" size="lg" variant="outline" disabled={isSubmitting}>
          {isSubmitting ? <Spinner data-icon="inline-start" /> : null}
          {t("login.sso_submit")}
        </Button>
      </FieldGroup>
    </form>
  );
}
