function handle(req) {
  const payload = req.body ?? {};
  switch (`${req.method} ${req.path}`) {
    case "GET /ether/health":
      return { status: 200, body: { status: "ok" } };
    case "POST /ether/v1/frontend/reader/.pairing/auth/device":
      if (typeof payload.deviceId !== "string" || !payload.deviceId.trim()) {
        return { status: 400, body: { error: "Device ID required" } };
      }
      return {
        status: 200,
        body: ether.frontend.quickConnect.initiate(payload),
      };
    case "POST /ether/v1/frontend/reader/.pairing/auth/token":
      if (typeof payload.secret !== "string" || !payload.secret) {
        return { status: 400, body: { error: "Polling secret required" } };
      }
      return {
        status: 200,
        body: ether.frontend.quickConnect.poll(payload.secret),
      };
    case "POST /ether/v1/frontend/reader/.pairing/auth/exchange":
      if (typeof payload.code !== "string" || !payload.code) {
        return { status: 400, body: { error: "Code required" } };
      }
      try {
        return { status: 200, body: ether.frontend.exchangeCode(payload.code) };
      } catch {
        return { status: 401, body: { error: "Code unavailable" } };
      }
    case "GET /ether/v1/frontend/reader/session":
      return { status: 200, body: { signedIn: true } };
    default:
      return { status: 404, body: { error: "Not found" } };
  }
}

globalThis.handle = handle;
