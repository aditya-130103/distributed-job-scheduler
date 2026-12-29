"use client";
import { useState, useEffect, useRef } from "react";
import { apiFetch } from "../lib/api";
export interface Person {
  id: string;
  name: string;
  email: string;
}
export default function PersonPicker({
  teamID,
  onSelect,
}: {
  teamID?: string;
  onSelect: (person: Person) => void;
}) {
  const [email, setEmail] = useState("");
  const [people, setPeople] = useState<Person[]>([]);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const controller = useRef<AbortController | null>(null);
  useEffect(() => () => controller.current?.abort(), []);
  async function search() {
    controller.current?.abort();
    const current = new AbortController();
    controller.current = current;
    setBusy(true);
    setMessage("");
    setPeople([]);
    try {
      const result = await apiFetch<Person[]>(
        `/directory?${new URLSearchParams({ email, ...(teamID ? { team_id: teamID } : {}) })}`,
        { signal: current.signal },
      );
      if (current.signal.aborted) return;
      setPeople(result);
      if (!result.length)
        setMessage(
          "No verified identity found. Ask the person to sign in once with their work account.",
        );
    } catch (e) {
      if (!current.signal.aborted)
        setMessage(e instanceof Error ? e.message : "Lookup failed");
    } finally {
      if (!current.signal.aborted) setBusy(false);
    }
  }
  return (
    <div className="space-y-2">
      <label className="block text-sm font-medium">
        Find a person by work email
      </label>
      <div className="flex gap-2">
        <input
          type="email"
          aria-label="Work email"
          className="border rounded-lg p-2 flex-1"
          value={email}
          onChange={(e) => {
            controller.current?.abort();
            setBusy(false);
            setEmail(e.target.value);
            setPeople([]);
            setMessage("");
          }}
        />
        <button
          type="button"
          className="border rounded-lg px-4"
          disabled={busy || !email}
          onClick={search}
        >
          {busy ? "Searching…" : "Find person"}
        </button>
      </div>
      {message && (
        <p role="status" className="text-sm text-gray-600">
          {message}
        </p>
      )}
      {people.map((person) => (
        <button
          type="button"
          key={person.id}
          className="block border rounded-lg p-3 w-full text-left hover:bg-indigo-50"
          onClick={() => onSelect(person)}
        >
          {person.name || person.email}
          <span className="block text-xs text-gray-500">{person.email}</span>
        </button>
      ))}
    </div>
  );
}
