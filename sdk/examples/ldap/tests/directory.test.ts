import { deepStrictEqual, equal, throws } from "node:assert/strict";
import { test } from "node:test";
import { encode } from "../src/ber";
import { type Directory, type Entry } from "../src/directory";
import { compileFilter, escapeFilter } from "../src/filter";
import {
  exactFilter,
  openLDAPGroups,
  resolve,
  storedID,
} from "../src/identity";

function entry(dn: string, attrs: Record<string, string[]>): Entry {
  return {
    dn,
    attributes: new Map(
      Object.entries(attrs).map(([key, values]) => [
        key.toLowerCase(),
        values.map(encode),
      ]),
    ),
  };
}

test("login input stays inside escaped assertions", () => {
  const filter = exactFilter(
    { login: "uid", userFilter: "(cn={username})", accountType: "" },
    "a*)(x=\0",
  );
  equal(filter, "(&(uid=a\\2a\\29\\28x=\\00)(cn=a\\2a\\29\\28x=\\00))");
  equal(compileFilter(filter)[0], 0xa0);
  deepStrictEqual(
    [...compileFilter("(cn=a*b)")],
    [0xa4, 12, 4, 2, 99, 110, 48, 6, 0x80, 1, 97, 0x82, 1, 98],
  );
  equal(escapeFilter(Uint8Array.of(0, 255, 42)), "\\00\\ff\\2a");
});

test("AD GUID is converted from directory byte order", () => {
  const user: Entry = {
    dn: "cn=user,dc=example",
    attributes: new Map([
      [
        "objectguid",
        [
          Uint8Array.of(
            0x33,
            0x22,
            0x11,
            0,
            0x55,
            0x44,
            0x77,
            0x66,
            0x88,
            0x99,
            0xaa,
            0xbb,
            0xcc,
            0xdd,
            0xee,
            0xff,
          ),
        ],
      ],
    ]),
  };
  equal(storedID(user, "objectGUID"), "00112233-4455-6677-8899-aabbccddeeff");
});

test("OpenLDAP walks both memberOf and reverse membership without looping", () => {
  const user = entry("uid=viewer,dc=example", {
    memberOf: ["cn=child,dc=example"],
  });
  const child = entry("cn=child,dc=example", { member: [user.dn] });
  const parent = entry("cn=parent,dc=example", {
    member: [child.dn],
    memberOf: [child.dn],
  });
  const directory: Directory = {
    bind: () => 0,
    close: () => {},
    search: (base, scope, _limit, filter) =>
      [child, parent].filter((group) =>
        scope === 0
          ? group.dn === base
          : filter.includes(
              "(member=" +
                escapeFilter(
                  new TextDecoder().decode(group.attributes.get("member")![0]),
                ) +
                ")",
            ),
      ),
  };
  const groups = openLDAPGroups(
    { groupBase: "dc=example", groupFilter: "(objectClass=groupOfNames)" },
    directory,
    user,
    ["memberOf"],
  );
  deepStrictEqual(
    groups.map((group) => group.dn),
    [child.dn, parent.dn],
  );
});

test("OpenLDAP rejects excessive nesting without partial groups", () => {
  const user = entry("uid=viewer,dc=example", {});
  const groups = Array.from({ length: 13 }, (_, i) =>
    entry("cn=" + i + ",dc=example", {}),
  );
  const members = [user, ...groups];
  const d: Directory = {
    bind: () => 0,
    close: () => {},
    search: (_base, _scope, _limit, filter) =>
      groups.filter((_, i) =>
        filter.includes("(member=" + members[i].dn + ")"),
      ),
  };
  throws(() =>
    openLDAPGroups(
      { groupBase: "dc=example", groupFilter: "(objectClass=groupOfNames)" },
      d,
      user,
      [],
    ),
  );
});

test("empty passwords never read settings, load secrets, or dial", () => {
  const unexpected = () => {
    throw new Error("unexpected host operation");
  };
  deepStrictEqual(
    resolve(
      "verify",
      { username: "owner", password: "" },
      unexpected,
      unexpected,
      unexpected,
    ),
    { active: false },
  );
});
