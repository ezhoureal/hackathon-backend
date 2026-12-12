# Rules and signals UI

React app that shows a user's active rules and the signals (alerts) they fired. It only reads:
`GET /users/{user_id}/rules` every 10 s and `GET /users/{user_id}/alerts?since=` every 2 s.

```bash
npm ci
npm run dev     # http://localhost:5173, engine expected on http://localhost:8080
npm test
npm run build   # type-checks, then writes dist/
```

In production the engine serves the built app itself: after `npm run build`, `alertengine serve` serves
`app/ui/dist` at `/` on the same origin as the API (flag `--ui-dir`, env `UI_DIR`). API paths keep their JSON
responses; any other GET gets `index.html`.

Set `ENGINE_URL` to use an engine elsewhere, for example `ENGINE_URL=https://engine.example.com npm run dev`.

A new operand or operator is displayed by its API name until it gets a line in `src/describe.ts`.
