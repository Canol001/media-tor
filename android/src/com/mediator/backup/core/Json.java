package com.mediator.backup.core;

import java.io.IOException;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** Just enough JSON for the server's answers, with no libraries. */
final class Json {
    private final Map<?, ?> values;

    private Json(Map<?, ?> values) {
        this.values = values;
    }

    static Json parse(String text) throws IOException {
        Reader r = new Reader(text);
        Object v = r.value(0);
        r.space();
        if (!(v instanceof Map) || r.at != text.length()) throw new IOException("unexpected answer from the server");
        return new Json((Map<?, ?>) v);
    }

    /** An object found inside a parsed answer. */
    static Json of(Object value) throws IOException {
        if (value instanceof Map) return new Json((Map<?, ?>) value);
        throw new IOException("unexpected answer from the server");
    }

    String string(String name) throws IOException {
        Object v = values.get(name);
        if (v instanceof String) return (String) v;
        throw new IOException("the answer lacks " + name);
    }

    long number(String name) throws IOException {
        Object v = values.get(name);
        if (v instanceof Number) return ((Number) v).longValue();
        throw new IOException("the answer lacks " + name);
    }

    boolean flag(String name) {
        return Boolean.TRUE.equals(values.get(name));
    }

    List<?> list(String name) throws IOException {
        Object v = values.get(name);
        if (v instanceof List) return (List<?>) v;
        throw new IOException("the answer lacks " + name);
    }

    static String quote(String s) {
        StringBuilder b = new StringBuilder("\"");
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c == '"' || c == '\\') b.append('\\').append(c);
            else if (c < 0x20) b.append(String.format("\\u%04x", (int) c));
            else b.append(c);
        }
        return b.append('"').toString();
    }

    private static final class Reader {
        private final String text;
        int at;

        Reader(String text) {
            this.text = text;
        }

        void space() {
            while (at < text.length() && Character.isWhitespace(text.charAt(at))) at++;
        }

        private char next() throws IOException {
            if (at >= text.length()) throw new IOException("the answer is cut short");
            return text.charAt(at++);
        }

        private boolean take(char c) {
            space();
            if (at < text.length() && text.charAt(at) == c) {
                at++;
                return true;
            }
            return false;
        }

        private void expect(char c) throws IOException {
            if (!take(c)) throw new IOException("unexpected answer from the server");
        }

        Object value(int depth) throws IOException {
            if (depth > 20) throw new IOException("the answer is too deep");
            space();
            if (take('{')) {
                Map<String, Object> map = new LinkedHashMap<>();
                if (take('}')) return map;
                do {
                    expect('"');
                    String key = string();
                    expect(':');
                    map.put(key, value(depth + 1));
                } while (take(','));
                expect('}');
                return map;
            }
            if (take('[')) {
                List<Object> list = new ArrayList<>();
                if (take(']')) return list;
                do {
                    list.add(value(depth + 1));
                } while (take(','));
                expect(']');
                return list;
            }
            if (take('"')) return string();
            int start = at;
            while (at < text.length() && "+-.eE0123456789truefalsn".indexOf(text.charAt(at)) >= 0) at++;
            String word = text.substring(start, at);
            switch (word) {
                case "true":
                    return true;
                case "false":
                    return false;
                case "null":
                    return null;
                default:
                    try {
                        if (word.matches("-?\\d+")) return Long.parseLong(word);
                        return Double.parseDouble(word);
                    } catch (NumberFormatException e) {
                        throw new IOException("unexpected answer from the server");
                    }
            }
        }

        private String string() throws IOException {
            StringBuilder b = new StringBuilder();
            while (true) {
                char c = next();
                if (c == '"') return b.toString();
                if (c != '\\') {
                    b.append(c);
                    continue;
                }
                char e = next();
                switch (e) {
                    case 'n': b.append('\n'); break;
                    case 't': b.append('\t'); break;
                    case 'r': b.append('\r'); break;
                    case 'b': b.append('\b'); break;
                    case 'f': b.append('\f'); break;
                    case 'u':
                        if (at + 4 > text.length()) throw new IOException("the answer is cut short");
                        try {
                            b.append((char) Integer.parseInt(text.substring(at, at + 4), 16));
                        } catch (NumberFormatException bad) {
                            throw new IOException("unexpected answer from the server");
                        }
                        at += 4;
                        break;
                    default: b.append(e);
                }
            }
        }
    }
}
