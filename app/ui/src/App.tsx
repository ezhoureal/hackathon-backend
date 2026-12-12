import { useState, type FormEvent } from "react";
import { Desk } from "./Desk";

const USER_KEY = "alert-engine.user";

export function App() {
  const [user, setUser] = useState(() => localStorage.getItem(USER_KEY) ?? "");

  const change = (next: string) => {
    if (next) localStorage.setItem(USER_KEY, next);
    else localStorage.removeItem(USER_KEY);
    setUser(next);
  };

  return user ? <Desk user={user} onSwitchUser={() => change("")} /> : <UserForm onSubmit={change} />;
}

function UserForm({ onSubmit }: { onSubmit: (user: string) => void }) {
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const user = String(new FormData(e.currentTarget).get("user")).trim();
    if (user) onSubmit(user);
  };
  return (
    <main className="welcome">
      <h1>Alert engine</h1>
      <form onSubmit={submit}>
        <label htmlFor="user">User ID</label>
        <div className="welcome-row">
          <input id="user" name="user" required maxLength={128} autoFocus autoComplete="off" spellCheck={false} />
          <button type="submit">Show rules and signals</button>
        </div>
        <p>The ID your rules were created under in the API.</p>
      </form>
    </main>
  );
}
