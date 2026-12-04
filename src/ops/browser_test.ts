import { assertEquals, assertRejects } from "@std/assert";
import { join } from "@std/path";
import { browserOps, type BrowserSession, browserSession } from "./browser.ts";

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

type Call = (
  op: keyof typeof browserOps,
  args: Record<string, unknown>,
) => Promise<unknown>;

/**
 * テスト用サイトを立てて、ブラウザ操作を呼ぶ関数を渡す。call は 1 つのブラウザを使い続け、
 * restart は呼ぶたびにブラウザを起動し直す。どちらも同じファイルにセッションを保存する。
 */
async function withSite(
  test: (base: string, workdir: string, call: Call, restart: Call) => Promise<
    void
  >,
) {
  const server = Deno.serve({ port: 0, onListen() {} }, site);
  const base = `http://localhost:${server.addr.port}`;
  const workdir = await Deno.makeTempDir();
  const path = join(await Deno.makeTempDir(), "browser.json");
  const using = (browser: BrowserSession): Call => (op, args) =>
    browserOps[op].run(args, { workdir, browser });
  const shared = browserSession(path, [base]);
  const restart: Call = async (op, args) => {
    const browser = browserSession(path, [base]);
    try {
      return await using(browser)(op, args);
    } finally {
      await browser.close();
    }
  };
  try {
    await test(
      `http://localhost:${server.addr.port}`,
      workdir,
      using(shared),
      restart,
    );
  } finally {
    await shared.close();
    await server.shutdown();
  }
}

Deno.test("ログインして一覧から詳細を開き、PDF を作業フォルダに保存する", () =>
  withSite(async (base, workdir, call) => {
    await call("browser.open", { url: `${base}/login` });
    await call("browser.click", {
      selector: "button",
      fill: {
        "[name=id]": "me",
        "[name=pw]": (origin: string) => {
          assertEquals(origin, base);
          return Promise.resolve("pw");
        },
      },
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
    assertEquals(await Deno.readTextFile(join(workdir, "2.pdf")), "%PDF-1.4");
    await assertRejects(() =>
      call("browser.download", { selector: "a.pdf", path: "../2.pdf" })
    );
  }));

Deno.test("止まった後は、保存した URL と Cookie から入力をやり直して続ける", () =>
  withSite(async (base, _, __, restart) => {
    await restart("browser.open", { url: `${base}/login` });
    await restart("browser.click", {
      selector: "button",
      fill: { "[name=id]": "me" },
    });
    await restart("browser.open", { url: "/detail/1" });
    assertEquals(
      await restart("browser.read", { selector: "h1" }),
      "/detail/1",
    );
  }));

Deno.test("origins の外へはページを移らない", () =>
  withSite(async (base, _, call) => {
    const outside = base.replace("localhost", "127.0.0.1");
    await assertRejects(() =>
      call("browser.open", { url: `${outside}/login` })
    );
  }));
