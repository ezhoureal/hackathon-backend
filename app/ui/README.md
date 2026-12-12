# Rules and signals UI

React app for a trader's desk: the signals (alerts) their rules fired, their active rules, and a form to
create and delete rules. It polls `GET /users/{user_id}/rules` every 10 s and `GET /users/{user_id}/alerts?since=`
every 2 s; a rule created or deleted here shows at once, before the next poll.

- **New rule** (button, or `N`): symbols as chips, price/indicator/number/fundamentals comparisons matched by
  all or any, a live preview in words, and *Edit as JSON* for nested conditions (the JSON is then what's sent).
  The engine's `400` reason is shown under the form as is.
- **Delete** on a rule card asks inline, removes the rule at once and puts it back if the engine refuses.
- **Charts**: click a symbol in a signal or a rule to open its candles (`GET /candles`) with this user's signals
  as markers, the clicked one highlighted. Daily rules open on `1day`, others on `1min`. Candles refresh at most
  every 30 s, matching the engine's cache, since each uncached load costs API credits. The view is in the URL
  (`/?symbol=BTC%2FUSD&interval=1min&alert=…`), so reload and back/forward work; `Escape` returns to the desk.
  Charts use TradingView's [Lightweight Charts](https://github.com/tradingview/lightweight-charts)
  (Apache-2.0), with its attribution logo left on as its license asks.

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
