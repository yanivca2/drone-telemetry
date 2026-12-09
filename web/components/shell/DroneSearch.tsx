"use client";

import { Search } from "lucide-react";
import { useRouter } from "next/navigation";
import { type FormEvent, useId, useState } from "react";

import { Input } from "@/components/ui/input";
import { isDroneId } from "@/lib/droneId";

/** Opens a drone's Inspector by its ID. */
export function DroneSearch() {
  const router = useRouter();
  const [value, setValue] = useState("");
  const [invalid, setInvalid] = useState(false);
  const errorId = useId();

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const id = value.trim();
    if (id === "") return;
    if (!isDroneId(id)) {
      setInvalid(true);
      return;
    }
    router.push(`/drones/${encodeURIComponent(id)}`);
  };

  return (
    <form role="search" aria-label="Drone" onSubmit={submit} className="relative w-full sm:w-64">
      <Search aria-hidden="true" className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
      <Input
        type="search"
        aria-label="Drone ID"
        placeholder="Drone ID, e.g. drn-0042"
        autoComplete="off"
        spellCheck={false}
        value={value}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? errorId : undefined}
        onChange={(e) => {
          setValue(e.target.value);
          setInvalid(false);
        }}
        className="pl-8"
      />
      {invalid && (
        <p id={errorId} role="alert" className="absolute top-full z-10 mt-1 rounded-md border bg-popover px-2 py-1 text-xs text-destructive shadow-sm">
          Not a drone ID
        </p>
      )}
    </form>
  );
}
