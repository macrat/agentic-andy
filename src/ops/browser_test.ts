import { assertEquals, assertRejects } from "@std/assert";
import { join } from "@std/path";
import { browserOps, browserSession } from "./browser.ts";
import type { OpContext } from "./op.ts";

/** ログインすると Cookie が付き、Cookie がなければ一覧と PDF を見せないサイト。 */
function site(request: Request): Response {
  const { pathname } = new URL(request.url);
  const html = (body: string) =>
    new Response(`<!doctype html><body>${body}</body>`, {
      headers: { "content-type": "text/html" },
    });
  if (pathname === "/login") {
    return html(`<form method="post" action="/session">
      <input name="id"><input name="pw" type="password"><button>login</button>
    </form>`);
  }
  if (pathname === "/session") {
    return new Response(null, {
      status: 303,
      headers: { location: "/list", "set-cookie": "sid=ok; Path=/" },
    });
  }
  if (request.headers.get("cookie") !== "sid=ok") {
    return new Response("forbidden", { status: 403 });
  }
  if (pathname === "/list") {
    return html(`<a class="r" href="/detail/1">one</a>
      <a class="r" href="/detail/2">two</a>`);
  }
  if (pathname.startsWith("/detail/")) {
    return html(
      `<h1>${pathname}</h1><a class="pdf" href="/doc${pathname}.pdf">pdf</a>`,
    );
  }
  return new Response("%PDF-1.4", {
    headers: {
      "content-type": "application/pdf",
      "content-disposition": "attachment; filename=doc.pdf",
    },
  });
}

async function withSite(test: (base: string, dir: string) => Promise<void>) {
  const server = Deno.serve({ port: 0, onListen() {} }, site);
  try {
    await test(
      `http://localhost:${server.addr.port}`,
      await Deno.makeTempDir(),
    );
  } finally {
    await server.shutdown();
  }
}

Deno.test("ログインして一覧から詳細を開き、PDF を作業フォルダに保存する", () =>
  withSite(async (base, workdir) => {
    const session = join(await Deno.makeTempDir(), "browser.json");
    const context: OpContext = { workdir, browser: browserSession(session) };
    const call = (op: string, args: Record<string, unknown>) =>
      browserOps[op](args, context);
    try {
      await call("browser.open", { url: `${base}/login` });
      await call("browser.click", {
        selector: "button",
        fill: { "[name=id]": "me", "[name=pw]": "pw" },
      });
      const links = await call("browser.read", {
        selector: "a.r",
        attribute: "href",
        all: true,
      });
      assertEquals(links, ["/detail/1", "/detail/2"]);
      assertEquals(await call("browser.read", { selector: "a.r", all: true }), [
        "one",
        "two",
      ]);

      await call("browser.open", { url: "/detail/2" });
      assertEquals(await call("browser.read", { selector: "h1" }), "/detail/2");
      const path = await call("browser.download", {
        selector: "a.pdf",
        path: "2.pdf",
      });
      assertEquals(path, "2.pdf");
      assertEquals(
        await Deno.readTextFile(join(workdir, String(path))),
        "%PDF-1.4",
      );
      await assertRejects(() =>
        call("browser.download", { selector: "a.pdf", path: "../2.pdf" })
      );
    } finally {
      await context.browser.close();
    }
  }));

Deno.test("止まった後は、保存した URL と Cookie から入力をやり直して続ける", () =>
  withSite(async (base, workdir) => {
    const session = join(await Deno.makeTempDir(), "browser.json");
    /** 実行を止めて再開するたびに、ブラウザを起動し直す。 */
    const restart = async (op: string, args: Record<string, unknown>) => {
      const browser = browserSession(session);
      try {
        return await browserOps[op](args, { workdir, browser });
      } finally {
        await browser.close();
      }
    };
    await restart("browser.open", { url: `${base}/login` });
    await restart("browser.click", {
      selector: "button",
      fill: { "[name=id]": "me" },
    });
    assertEquals(
      await restart("browser.read", { selector: "a.r", all: true }),
      ["one", "two"],
    );
  }));

Deno.test("入力に失敗しても、エラーメッセージに値を出さない", () =>
  withSite(async (base, workdir) => {
    const context = {
      workdir,
      browser: browserSession(join(await Deno.makeTempDir(), "browser.json")),
    };
    try {
      await browserOps["browser.open"]({ url: `${base}/login` }, context);
      const error = await assertRejects(() =>
        browserOps["browser.click"](
          { selector: "button", fill: { button: "button-secret" } },
          context,
        )
      );
      assertEquals(String(error).includes("button-secret"), false);
    } finally {
      await context.browser.close();
    }
  }));
