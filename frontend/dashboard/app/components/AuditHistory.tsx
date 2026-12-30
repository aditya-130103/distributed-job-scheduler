"use client";

import {
  AppWindow,
  History,
  KeyRound,
  ShieldCheck,
  UsersRound,
} from "lucide-react";

export interface AuditEvent {
  id: string;
  actor_name: string;
  actor_email?: string;
  actor_user_id: string;
  action: string;
  resource_id: string;
  created_at: string;
  details: Record<string, unknown>;
  member_name?: string | null;
  application_name?: string | null;
  key_name?: string | null;
}

const categories = {
  Team: { icon: ShieldCheck, color: "bg-indigo-50 text-indigo-700" },
  Application: { icon: AppWindow, color: "bg-sky-50 text-sky-700" },
  Member: { icon: UsersRound, color: "bg-violet-50 text-violet-700" },
  "API key": { icon: KeyRound, color: "bg-amber-50 text-amber-800" },
  "Callback key": {
    icon: ShieldCheck,
    color: "bg-emerald-50 text-emerald-800",
  },
  Other: { icon: History, color: "bg-gray-100 text-gray-600" },
};

type Summary = {
  category: keyof typeof categories;
  description: string;
  context?: string;
};

function summarize(event: AuditEvent, teamName: string): Summary {
  const text = (key: string) =>
    typeof event.details[key] === "string" ? event.details[key].trim() : "";
  const member = event.member_name || "a team member";
  const application = text("name") || event.application_name;
  const keyName = text("name") || event.key_name;
  const key = keyName ? `the “${keyName}” API key` : "an API key";
  const keyContext = event.application_name
    ? `Application: ${event.application_name}`
    : undefined;
  const role = text("role");
  const previous = text("previous_role");

  switch (event.action) {
    case "team.created":
      return {
        category: "Team",
        description: `created the ${text("name") || teamName} team.`,
        context: event.member_name
          ? `First owner: ${event.member_name}`
          : undefined,
      };
    case "team.first_owner_assigned":
      return {
        category: "Team",
        description: `assigned ${member} as the first owner.`,
      };
    case "application.created":
      return {
        category: "Application",
        description: application
          ? `registered the ${application} application.`
          : "registered an application.",
      };
    case "application.state_changed": {
      const state = event.details.enabled;
      const change =
        state === true ? "enabled" : state === false ? "disabled" : "updated";
      return {
        category: "Application",
        description: `${change} ${application ? `the ${application} application` : "an application"}.`,
      };
    }
    case "member.changed":
      return {
        category: "Member",
        description: !previous
          ? `added ${member}${role ? ` as ${role}` : " to the team"}.`
          : previous === role
            ? `confirmed ${member}’s ${role} access.`
            : `changed ${member}’s role${role ? ` to ${role}` : ""}.`,
        context:
          previous && previous !== role && role
            ? `${previous} → ${role}`
            : undefined,
      };
    case "member.removed":
      return {
        category: "Member",
        description: `removed ${member} from the team.`,
        context: previous ? `Previous role: ${previous}` : undefined,
      };
    case "key.created":
      return {
        category: "API key",
        description: `created ${key}.`,
        context: keyContext,
      };
    case "key.revoked":
      return {
        category: "API key",
        description: `revoked ${key}.`,
        context: keyContext,
      };
    case "webhook_key.staged":
      return {
        category: "Callback key",
        description: "staged a callback signing key.",
        context: keyContext,
      };
    case "webhook_key.activated":
      return {
        category: "Callback key",
        description: "activated a callback signing key.",
        context: keyContext,
      };
    case "webhook_key.revoked":
      return {
        category: "Callback key",
        description: "revoked a callback signing key.",
        context: keyContext,
      };
    default:
      return { category: "Other", description: "recorded an access change." };
  }
}

export default function AuditHistory({
  events,
  teamName,
  loading,
  unavailable,
}: {
  events: AuditEvent[];
  teamName: string;
  loading: boolean;
  unavailable: boolean;
}) {
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  return (
    <section
      aria-labelledby="access-history-title"
      className="overflow-hidden rounded-xl border border-[#E5E7EB] bg-white"
    >
      <div className="flex flex-wrap items-start justify-between gap-3 border-b border-[#E5E7EB] p-5">
        <div>
          <h2
            id="access-history-title"
            className="text-lg font-semibold text-gray-900"
          >
            Access history
          </h2>
          <p className="mt-1 text-sm text-gray-500">
            Who changed team access, applications, API keys, and callback
            signing keys.
          </p>
        </div>
        {!loading && !unavailable && (
          <span className="rounded-full bg-gray-100 px-3 py-1 text-xs font-medium text-gray-600">
            {events.length} {events.length === 1 ? "event" : "events"}
          </span>
        )}
      </div>
      {loading ? (
        <p role="status" className="p-8 text-sm text-gray-500">
          Loading access history…
        </p>
      ) : unavailable ? (
        <p className="p-8 text-sm text-gray-500">
          Access history could not be loaded. Refresh the page to try again.
        </p>
      ) : events.length === 0 ? (
        <div className="p-10 text-center">
          <History
            aria-hidden="true"
            className="mx-auto mb-3 text-gray-400"
            size={28}
          />
          <p className="font-medium text-gray-900">No access changes yet</p>
          <p className="mt-1 text-sm text-gray-500">
            Team, member, application, and key changes will appear here.
          </p>
        </div>
      ) : (
        <ol className="divide-y divide-[#E5E7EB]">
          {events.map((event) => {
            const summary = summarize(event, teamName);
            const { icon: Icon, color } = categories[summary.category];
            const date = new Date(event.created_at);
            return (
              <li key={event.id} className="flex gap-4 p-5">
                <div
                  className={`flex h-9 w-9 shrink-0 items-center justify-center rounded-full ${color}`}
                >
                  <Icon size={17} aria-hidden="true" />
                </div>
                <div className="min-w-0 flex-1">
                  <div className="mb-2 flex flex-wrap items-center gap-2">
                    <span
                      className={`rounded-full px-2 py-0.5 text-xs font-medium ${color}`}
                    >
                      {summary.category}
                    </span>
                    <time
                      dateTime={event.created_at}
                      title={date.toLocaleString(undefined, {
                        timeZoneName: "short",
                      })}
                      className="text-xs text-gray-500"
                    >
                      {date.toLocaleString(undefined, {
                        dateStyle: "medium",
                        timeStyle: "short",
                      })}
                    </time>
                  </div>
                  <p className="break-words text-sm leading-6 text-gray-900">
                    <strong>
                      {event.actor_name ||
                        event.actor_email ||
                        "A platform user"}
                    </strong>{" "}
                    {summary.description}
                  </p>
                  {summary.context && (
                    <p className="mt-1 break-words text-sm text-gray-500">
                      {summary.context}
                    </p>
                  )}
                  <details className="mt-3 text-xs text-gray-500">
                    <summary className="w-fit cursor-pointer rounded py-1 font-medium focus-visible:outline-2 focus-visible:outline-indigo-600">
                      Technical details
                    </summary>
                    <div className="mt-2 space-y-3 rounded-lg border border-gray-200 bg-gray-50 p-3">
                      <dl className="grid gap-2 sm:grid-cols-[7rem_1fr]">
                        {Object.entries({
                          "Event ID": event.id,
                          "Recorded action": event.action,
                          "Actor ID": event.actor_user_id,
                          "Resource ID": event.resource_id,
                        }).map(([label, value]) => (
                          <div key={label} className="contents">
                            <dt className="font-medium text-gray-600">
                              {label}
                            </dt>
                            <dd className="break-all font-mono text-gray-700">
                              {value}
                            </dd>
                          </div>
                        ))}
                      </dl>
                      <p className="font-medium text-gray-600">
                        Recorded fields
                      </p>
                      <pre className="whitespace-pre-wrap break-all text-gray-700">
                        {JSON.stringify(event.details, null, 2)}
                      </pre>
                    </div>
                  </details>
                </div>
              </li>
            );
          })}
        </ol>
      )}
      <p className="border-t border-[#E5E7EB] px-5 py-3 text-xs text-gray-500">
        Latest 100 events, newest first · Times in {zone}. Key secrets and login
        tokens are never included.
      </p>
    </section>
  );
}
