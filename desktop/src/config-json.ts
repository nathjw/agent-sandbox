import {
  applyEdits,
  getNodePath,
  modify,
  parseTree,
  printParseErrorCode,
  type Node,
  type ParseError,
} from "jsonc-parser";

export function readJSON(text: string) {
  const errors: ParseError[] = [];
  const node = parseTree(text, errors, {
    disallowComments: true,
    allowTrailingComma: false,
  });
  if (!node || errors.length) {
    const first = errors[0];
    const lines = text.slice(0, first?.offset || 0).split("\n");
    return {
      error:
        (first ? printParseErrorCode(first.error) : "Expected a JSON value") +
        " at line " +
        lines.length +
        ", column " +
        (lines.at(-1)!.length + 1),
    };
  }
  // JSON paths would be ambiguous for duplicate keys. Leave repair to raw mode.
  function unique(n: Node): boolean {
    const children = n.children ?? [];
    if (
      n.type === "object" &&
      new Set(children.map((c) => c.children![0].value)).size !==
        children.length
    )
      return false;
    return children.every(unique);
  }
  if (!unique(node))
    return {
      error:
        "Duplicate keys. Use Raw JSON to give each property a unique name.",
    };
  return { node };
}

// Replace only the exact token, preserving sibling objects, key order, numeric
// precision and whitespace. Never serialize a typed subset of the document.
export function replaceToken(text: string, node: Node, token: string) {
  return (
    text.slice(0, node.offset) + token + text.slice(node.offset + node.length)
  );
}

export function changeChild(
  text: string,
  parent: Node,
  name: string | number,
  value: unknown,
) {
  const path = [...getNodePath(parent), name];
  return applyEdits(
    text,
    modify(text, path, value, {
      formattingOptions: {
        insertSpaces: true,
        tabSize: 2,
        eol: text.includes("\r\n") ? "\r\n" : "\n",
      },
    }),
  );
}
