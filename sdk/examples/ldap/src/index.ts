// Ether handles the private sign-in routes with its LDAP driver.
export function handle(req: { method: string; path: string }) {
  if (req.method === "GET" && req.path === "/ether/health") {
    return { status: 200, body: { status: "ok" } };
  }
  if (req.method === "POST" && req.path === "/ether/configure") {
    return { status: 200, body: { errors: {} } };
  }
  return { status: 404, body: "" };
}
