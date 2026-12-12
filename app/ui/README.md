# Rules and signals UI

React app that shows a user's active rules and the signals (alerts) they fired. It only reads:
`GET /users/{user_id}/rules` every 10 s and `GET /users/{user_id}/alerts?since=` every 2 s.

```bash
npm ci
npm run dev     # http://localhost:5173, engine expected on http://localhost:8080
npm test
npm run build   # type-checks, then writes dist/
```

Set `ENGINE_URL` to use an engine elsewhere, for example `ENGINE_URL=https://engine.example.com npm run dev`.

A new operand or operator is displayed by its API name until it gets a line in `src/describe.ts`.
