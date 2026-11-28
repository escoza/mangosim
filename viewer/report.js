"use strict";
/* The browser renderer of a mangosim report (viewer/SPEC.md). It fills the
   shell page, which the server renders from the same template, from the
   document named by main's data-doc and the files named by data-file. It
   knows the slot attributes and nothing about the document's fields, labels
   or sections; data reaches the page only through textContent. On any error
   main stays hidden and the status paragraph says what went wrong. */
(function () {
  var main = document.querySelector("main");
  var status = document.getElementById("status");

  /* The text rules both renderers follow: U+0000 becomes U+FFFD, and CR LF
     and a lone CR become LF (the HTML parser does both on the server page). */
  function put(el, s) {
    el.textContent = s.replace(/\u0000/g, "�").replace(/\r\n?/g, "\n");
  }

  /* look returns the value at a dotted path, or undefined. */
  function look(scope, path) {
    return path.split(".").reduce(function (v, k) {
      return v !== null && typeof v === "object" && Object.prototype.hasOwnProperty.call(v, k) ? v[k] : undefined;
    }, scope);
  }

  /* on is the truth rule of data-if and data-unless, the same as slotOn in
     report.go. */
  function on(v) {
    return v === true || (typeof v === "string" && v !== "" && v !== "0");
  }

  function num(s) {
    return typeof s === "string" && s.match(/^(0|[1-9][0-9]*)$/) ? Number(s) : NaN;
  }

  function conditionals(doc) {
    document.querySelectorAll("[data-if],[data-unless]").forEach(function (el) {
      var keep = el.dataset.if !== undefined ? on(look(doc, el.dataset.if)) : !on(look(doc, el.dataset.unless));
      if (!keep) {
        el.remove();
      }
    });
  }

  function fields(root, scope) {
    root.querySelectorAll("[data-f]").forEach(function (el) {
      var v = look(scope, el.dataset.f);
      if (typeof v !== "string") {
        throw new Error("the document has no text at " + el.dataset.f);
      }
      put(el, v);
    });
  }

  /* A list's data-except names, separated by spaces, the rows it leaves out:
     an item whose value at the row's first field is one of them gets no row
     (the server page ranges over the same rows: unlinked, in report.go). */
  function lists(doc) {
    document.querySelectorAll("[data-each]").forEach(function (list) {
      var items = look(doc, list.dataset.each), row = list.querySelector("template");
      if (!Array.isArray(items) || row === null) {
        throw new Error("the document has no list at " + list.dataset.each);
      }
      var first = row.content.querySelector("[data-f]"), leftOut = list.dataset.except === undefined ? [] : list.dataset.except.split(" ");
      items.forEach(function (item) {
        if (first !== null && leftOut.indexOf(look(item, first.dataset.f)) >= 0) {
          return;
        }
        var copy = row.content.cloneNode(true);
        fields(copy, item);
        list.insertBefore(copy, row);
      });
      row.remove();
    });
  }

  /* slices applies the stored cut, under the same guard as CheckCut. */
  function slices(doc, got) {
    document.querySelectorAll("[data-slice]").forEach(function (el) {
      var data = got[el.dataset.file], cut = look(doc, el.dataset.cut) || {};
      var first = num(cut.head_bytes), last = num(cut.tail_bytes);
      if (!(first + last <= num(main.dataset.cap) && first + last <= data.length && num(cut.bytes) === data.length)) {
        throw new Error("the document's cut does not fit " + el.dataset.file);
      }
      var part = {first: data.subarray(0, first), last: data.subarray(data.length - last)}[el.dataset.slice];
      if (part === undefined) {
        throw new Error("no slice " + el.dataset.slice);
      }
      put(el, new TextDecoder("utf-8").decode(part));
    });
  }

  function load(n) {
    return fetch(n).then(function (r) {
      if (!r.ok) {
        throw new Error("could not load " + n + ": HTTP " + r.status);
      }
      return r.arrayBuffer();
    }, function () {
      throw new Error("could not load " + n + (location.protocol === "file:" ?
        ": a page opened from disk cannot load what sits beside it. Run: mangosim serve <this directory>" :
        ". Run: mangosim serve <this directory>"));
    });
  }

  var names = [main.dataset.doc];
  document.querySelectorAll("[data-file]").forEach(function (el) {
    if (names.indexOf(el.dataset.file) < 0) {
      names.push(el.dataset.file);
    }
  });
  Promise.all(names.map(load)).then(function (bufs) {
    var doc = JSON.parse(new TextDecoder("utf-8").decode(bufs[0])), got = {};
    names.forEach(function (n, i) {
      got[n] = new Uint8Array(bufs[i]);
    });
    if (doc === null || typeof doc !== "object" || doc.format !== main.dataset.format) {
      throw new Error(main.dataset.doc + " has format " + JSON.stringify(doc && doc.format) + " and this page reads " +
        main.dataset.format + ". Run: mangosim serve <this directory> with the mangosim that wrote it");
    }
    conditionals(doc);
    fields(document, doc);
    lists(doc);
    slices(doc, got);
    status.remove();
    main.hidden = false;
  }).catch(function (e) {
    status.textContent = e.message;
  });
})();
