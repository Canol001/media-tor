package com.mediator.backup.core;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.io.UnsupportedEncodingException;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.security.GeneralSecurityException;
import java.security.MessageDigest;
import java.security.cert.CertificateException;
import java.security.cert.X509Certificate;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

import javax.crypto.Mac;
import javax.crypto.spec.SecretKeySpec;
import javax.net.ssl.HttpsURLConnection;
import javax.net.ssl.SSLContext;
import javax.net.ssl.TrustManager;
import javax.net.ssl.X509TrustManager;

/**
 * Talks to a MEDIA-TOR server. It uses nothing from Android, so it can be
 * tested on a computer.
 *
 * The server has its own certificate, so the usual checks cannot apply. Instead
 * exactly one certificate is accepted: the one proven, during pairing, to belong
 * to whoever showed the pairing code.
 */
public final class Server {
    /** An answer from the server saying no. */
    public static final class Refused extends IOException {
        public final int status;

        Refused(int status, String message) {
            super(message);
            this.status = status;
        }
    }

    /** What pairing gives the phone to keep. */
    public static final class Pairing {
        public String address, fingerprint, token, name, user;
        /** Every address the server may be found at, the working one first. */
        public List<String> addresses;
    }

    /** What the square code on the server's web page carries. */
    public static final class Invite {
        public final String code, fingerprint;
        public final List<String> addresses;

        private Invite(String code, String fingerprint, List<String> addresses) {
            this.code = code;
            this.fingerprint = fingerprint;
            this.addresses = addresses;
        }

        /**
         * Reads "c=CODE&f=FINGERPRINT&a=ADDRESS&a=ADDRESS", as encoded in a
         * link. A link can come from anywhere, so every part is checked.
         */
        public static Invite parse(String query) {
            String code = null, fingerprint = null;
            List<String> addresses = new ArrayList<>();
            for (String part : (query == null ? "" : query).split("&")) {
                int equals = part.indexOf('=');
                if (equals < 0) continue;
                String name = part.substring(0, equals), value = decode(part.substring(equals + 1));
                if (name.equals("c")) code = value;
                if (name.equals("f")) fingerprint = value;
                if (name.equals("a") && addresses.size() < 6 && value.matches("[A-Za-z0-9.\\-\\[\\]:]{1,100}")) {
                    addresses.add(baseOf(value));
                }
            }
            if (code == null || !code.matches("[A-Za-z0-9-]{12,20}") || fingerprint == null
                    || !fingerprint.matches("[0-9a-f]{64}") || addresses.isEmpty()) {
                throw new IllegalArgumentException("This link is incomplete");
            }
            return new Invite(code, fingerprint, addresses);
        }

        private static String decode(String value) {
            try {
                return URLDecoder.decode(value, "UTF-8");
            } catch (UnsupportedEncodingException e) {
                throw new IllegalStateException(e);
            }
        }
    }

    /** A file to back up. */
    public static final class Item {
        public final String path;
        public final long size, modified;

        public Item(String path, long size, long modified) {
            this.path = path;
            this.size = size;
            this.modified = modified;
        }
    }

    /** Where a file's bytes come from. */
    public interface Source {
        /** Opens the file positioned at offset. */
        InputStream open(long offset) throws IOException;
    }

    public interface Progress {
        void sent(long bytes, long total);

        boolean cancelled();
    }

    public static final class Cancelled extends IOException {
        Cancelled() {
            super("stopped");
        }
    }

    private static final int CONNECT_TIMEOUT = 10_000;
    private static final int READ_TIMEOUT = 60_000;
    private static final int PROBE_TIMEOUT = 4_000;

    private final String base, token, fingerprint;
    private int connectTimeout = CONNECT_TIMEOUT;

    public Server(String address, String fingerprint, String token) {
        this.base = baseOf(address);
        this.fingerprint = fingerprint;
        this.token = token;
    }

    /** Accepts "host", "host:port" or a full https address. */
    public static String baseOf(String address) {
        String a = address.trim();
        if (a.toLowerCase(Locale.ROOT).startsWith("https://")) a = a.substring(8);
        if (a.toLowerCase(Locale.ROOT).startsWith("http://")) a = a.substring(7);
        int slash = a.indexOf('/');
        if (slash >= 0) a = a.substring(0, slash);
        if (a.isEmpty() || a.contains("@") || a.contains(" ")) {
            throw new IllegalArgumentException("The address should look like 192.168.1.20:8444");
        }
        boolean hasPort = a.startsWith("[") ? a.contains("]:") : a.indexOf(':') >= 0;
        return "https://" + a + (hasPort ? "" : ":8444");
    }

    // --- Pairing ---

    public static Pairing pair(String address, String code, String phoneName) throws IOException {
        // A typed address: first learn which certificate the server presents.
        Server unknown = new Server(address, null, null);
        String[] seen = new String[1];
        unknown.request("GET", "/phone/hello", null, 0, seen);
        return pairWith(unknown.base, seen[0], code, phoneName);
    }

    /** Pairs from a scanned code, which already says which certificate to trust. */
    public static Pairing pair(Invite invite, String phoneName) throws IOException {
        String address = find(invite.addresses, invite.fingerprint);
        return pairWith(address, invite.fingerprint, invite.code, phoneName);
    }

    /**
     * Returns the first address at which the server with this certificate
     * answers. Nothing secret is sent while looking.
     */
    public static String find(List<String> addresses, String fingerprint) throws IOException {
        IOException problem = new IOException("no server address is known");
        for (String address : addresses) {
            try {
                Server server = new Server(address, fingerprint, null);
                server.connectTimeout = PROBE_TIMEOUT;
                server.request("GET", "/phone/hello", null, 0, null);
                return server.base;
            } catch (IOException e) {
                problem = e;
            }
        }
        throw problem;
    }

    private static Pairing pairWith(String address, String certificate, String code, String phoneName) throws IOException {
        // Prove knowledge of the code for that certificate only, and require
        // the server to prove the same.
        Server pinned = new Server(address, certificate, null);
        String body = "{\"name\":" + Json.quote(phoneName) + ",\"proof\":" + Json.quote(proof(code, "phone", certificate)) + "}";
        Json answer;
        try {
            answer = pinned.json("POST", "/phone/pair", body);
        } catch (Refused e) {
            if (e.status == 401) throw new Refused(401, "the pairing code is wrong or has expired");
            throw e;
        }
        if (!MessageDigest.isEqual(proof(code, "server", certificate).getBytes(StandardCharsets.US_ASCII),
                answer.string("proof").getBytes(StandardCharsets.US_ASCII))) {
            throw new IOException("This server does not know the pairing code. Check the address.");
        }
        Pairing p = new Pairing();
        p.address = pinned.base;
        p.fingerprint = certificate;
        p.addresses = new ArrayList<>();
        p.addresses.add(pinned.base);
        for (Object other : answer.list("addresses")) {
            String base = baseOf(String.valueOf(other));
            if (!p.addresses.contains(base)) p.addresses.add(base);
        }
        p.token = answer.string("token");
        p.name = answer.string("name");
        p.user = answer.string("user");
        return p;
    }

    static String proof(String code, String role, String fingerprint) throws IOException {
        String key = code.replace("-", "").replace(" ", "").toUpperCase(Locale.ROOT);
        if (key.isEmpty()) throw new IOException("Enter the pairing code");
        try {
            Mac mac = Mac.getInstance("HmacSHA256");
            mac.init(new SecretKeySpec(key.getBytes(StandardCharsets.UTF_8), "HmacSHA256"));
            return hex(mac.doFinal((role + "\n" + fingerprint).getBytes(StandardCharsets.UTF_8)));
        } catch (GeneralSecurityException e) {
            throw new IOException(e);
        }
    }

    // --- Backup ---

    /** Returns the positions of the items the server does not have. */
    public List<Integer> missing(List<Item> items) throws IOException {
        StringBuilder body = new StringBuilder("{\"files\":[");
        for (int i = 0; i < items.size(); i++) {
            Item it = items.get(i);
            if (i > 0) body.append(',');
            body.append("{\"path\":").append(Json.quote(it.path)).append(",\"size\":").append(it.size).append('}');
        }
        body.append("]}");
        List<Integer> out = new ArrayList<>();
        for (Object v : json("POST", "/phone/have", body.toString()).list("missing")) {
            int i = ((Number) v).intValue();
            if (i >= 0 && i < items.size()) out.add(i);
        }
        return out;
    }

    /** Sends one file, continuing an earlier attempt where it stopped. */
    public void upload(Item item, Source source, Progress progress) throws IOException {
        String start = "{\"path\":" + Json.quote(item.path) + ",\"size\":" + item.size + ",\"modified\":" + item.modified + "}";
        Json state = json("POST", "/phone/uploads", start);
        int chunk = (int) Math.max(64 * 1024, Math.min(state.number("chunkSize"), 8L << 20));
        String id = state.string("id");
        long offset = state.number("offset");
        if (state.flag("done")) return;

        InputStream in = source.open(offset);
        try {
            byte[] buffer = new byte[64 * 1024];
            int conflicts = 0;
            while (true) {
                if (progress.cancelled()) throw new Cancelled();
                long length = Math.min(chunk, item.size - offset);
                HttpsURLConnection c = open("POST", "/phone/uploads/" + id + "?offset=" + offset);
                c.setRequestProperty("Content-Type", "application/octet-stream");
                c.setDoOutput(true);
                c.setFixedLengthStreamingMode(length);
                try (OutputStream body = c.getOutputStream()) {
                    long left = length;
                    while (left > 0) {
                        int n = in.read(buffer, 0, (int) Math.min(buffer.length, left));
                        if (n < 0) throw new IOException("the file changed while being sent");
                        body.write(buffer, 0, n);
                        left -= n;
                        progress.sent(offset + length - left, item.size);
                        if (progress.cancelled()) throw new Cancelled();
                    }
                }
                Json answer;
                try {
                    answer = Json.parse(read(c, null));
                } catch (Refused e) {
                    // The server is at another position, for example because an
                    // earlier request arrived late. Ask where to continue.
                    if (e.status != 409 || ++conflicts > 3) throw e;
                    answer = json("POST", "/phone/uploads", start);
                }
                if (answer.flag("done")) return;
                long next = answer.number("offset");
                if (next != offset + length) {
                    in.close();
                    in = source.open(next);
                }
                offset = next;
            }
        } finally {
            in.close();
        }
    }

    // --- HTTP ---

    private Json json(String method, String path, String body) throws IOException {
        byte[] raw = body == null ? null : body.getBytes(StandardCharsets.UTF_8);
        return Json.parse(request(method, path, raw, raw == null ? 0 : raw.length, null));
    }

    private String request(String method, String path, byte[] body, int length, String[] seen) throws IOException {
        HttpsURLConnection c = open(method, path);
        if (body != null) {
            c.setRequestProperty("Content-Type", "application/json");
            c.setDoOutput(true);
            c.setFixedLengthStreamingMode(length);
            try (OutputStream out = c.getOutputStream()) {
                out.write(body, 0, length);
            }
        }
        return read(c, seen);
    }

    private HttpsURLConnection open(String method, String path) throws IOException {
        HttpsURLConnection c = (HttpsURLConnection) new URL(base + path).openConnection();
        try {
            SSLContext context = SSLContext.getInstance("TLS");
            context.init(null, new TrustManager[]{new Pinned(fingerprint)}, null);
            c.setSSLSocketFactory(context.getSocketFactory());
        } catch (GeneralSecurityException e) {
            throw new IOException(e);
        }
        // The certificate itself is checked, so the name in the address need not be in it.
        c.setHostnameVerifier((host, session) -> true);
        c.setRequestMethod(method);
        c.setConnectTimeout(connectTimeout);
        c.setReadTimeout(READ_TIMEOUT);
        c.setInstanceFollowRedirects(false);
        if (token != null) c.setRequestProperty("Authorization", "Bearer " + token);
        return c;
    }

    private static String read(HttpsURLConnection c, String[] seen) throws IOException {
        int status = c.getResponseCode();
        if (seen != null) {
            try {
                seen[0] = fingerprintOf((X509Certificate) c.getServerCertificates()[0]);
            } catch (GeneralSecurityException e) {
                throw new IOException(e);
            }
        }
        InputStream in = status < HttpURLConnection.HTTP_BAD_REQUEST ? c.getInputStream() : c.getErrorStream();
        String text = "";
        if (in != null) {
            try (InputStream body = in) {
                ByteArrayOutputStream out = new ByteArrayOutputStream();
                byte[] buffer = new byte[8192];
                for (int n; (n = body.read(buffer)) >= 0; ) {
                    if (out.size() > 1 << 20) throw new IOException("the answer is too long");
                    out.write(buffer, 0, n);
                }
                text = new String(out.toByteArray(), StandardCharsets.UTF_8);
            }
        }
        if (status != HttpURLConnection.HTTP_OK) {
            // Java does not always pass on the explanation of a 401.
            String message = status == 401 ? "this phone is no longer paired" : "the server answered " + status;
            try {
                message = Json.parse(text).string("error");
            } catch (IOException ignored) {
                // Not JSON: the status says enough.
            }
            throw new Refused(status, message);
        }
        return text;
    }

    /** Accepts one certificate; with no fingerprint, any, for pairing only. */
    private static final class Pinned implements X509TrustManager {
        private final String expected;

        Pinned(String expected) {
            this.expected = expected;
        }

        @Override
        public void checkClientTrusted(X509Certificate[] chain, String type) throws CertificateException {
            throw new CertificateException("not used");
        }

        @Override
        public void checkServerTrusted(X509Certificate[] chain, String type) throws CertificateException {
            if (chain == null || chain.length == 0) throw new CertificateException("no certificate");
            try {
                if (expected != null && !expected.equals(fingerprintOf(chain[0]))) {
                    throw new CertificateException("This is not the server this phone was paired with");
                }
            } catch (CertificateException e) {
                throw e;
            } catch (GeneralSecurityException e) {
                throw new CertificateException(e);
            }
        }

        @Override
        public X509Certificate[] getAcceptedIssuers() {
            return new X509Certificate[0];
        }
    }

    static String fingerprintOf(java.security.cert.Certificate certificate) throws GeneralSecurityException {
        return hex(MessageDigest.getInstance("SHA-256").digest(certificate.getEncoded()));
    }

    private static String hex(byte[] bytes) {
        StringBuilder b = new StringBuilder(bytes.length * 2);
        for (byte x : bytes) b.append(Character.forDigit((x >> 4) & 15, 16)).append(Character.forDigit(x & 15, 16));
        return b.toString();
    }
}
