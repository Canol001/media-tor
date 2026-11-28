package com.mediator.backup.core;

import java.io.ByteArrayInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.util.Arrays;
import java.util.Collections;
import java.util.List;
import java.util.Random;

/**
 * Runs the app's server code on a computer against a real server.
 * Arguments: "backup address code folder", "scan address query" or "removed folder".
 */
public final class CoreTest {
    private static int failures;

    private static void check(String what, boolean ok) {
        System.out.println((ok ? "ok   " : "FAIL ") + what);
        if (!ok) failures++;
    }

    interface Attempt {
        void run() throws Exception;
    }

    private static String failure(Attempt a) {
        try {
            a.run();
            return "";
        } catch (Exception e) {
            return e.getClass().getSimpleName() + ": " + e.getMessage();
        }
    }

    private static Server.Progress cancelAfter(long bytes) {
        return new Server.Progress() {
            private long reached;

            @Override
            public void sent(long sent, long total) {
                reached = sent;
            }

            @Override
            public boolean cancelled() {
                return reached > bytes;
            }
        };
    }

    public static void main(String[] args) throws Exception {
        if (args[0].equals("removed")) {
            List<String> saved = Files.readAllLines(Paths.get(args[1], "pairing"));
            Server server = new Server(saved.get(0), saved.get(1), saved.get(2));
            String f = failure(() -> server.missing(Arrays.asList(new Server.Item("a", 1, 0))));
            check("a removed phone is refused: " + f, f.contains("no longer paired"));
        } else if (args[0].equals("scan")) {
            scan(args[1], args[2]);
        } else {
            names();
            invites();
            backup(args[1], args[2], Paths.get(args[3]));
        }
        System.out.println("failures: " + failures);
        System.exit(failures == 0 ? 0 : 1);
    }

    private static void names() {
        check("ordinary path", Names.path("DCIM/Camera/", "IMG_1.jpg").equals("DCIM/Camera/IMG_1.jpg"));
        check("awkward names are made safe", Names.path("../My: Music?/", "a*b|c.mp3 ").equals("._/My_ Music_/a_b_c.mp3_"));
        check("reserved and empty names", Names.path(null, "NUL.txt").equals("_NUL.txt") && Names.path("/", "").equals("_")
                && Names.path(null, "..").equals("._"));
        char[] longName = new char[300];
        Arrays.fill(longName, 'é');
        String cut = Names.clean(new String(longName) + ".jpeg");
        check("long names are shortened and keep their type",
                cut.getBytes(StandardCharsets.UTF_8).length <= 240 && cut.endsWith(".jpeg"));
        check("addresses", Server.baseOf("192.168.1.2").equals("https://192.168.1.2:8444")
                && Server.baseOf(" https://host:9000/x ").equals("https://host:9000")
                && failure(() -> Server.baseOf("a b")).startsWith("IllegalArgument"));
    }

    private static void invites() {
        String f = String.join("", Collections.nCopies(64, "a"));
        Server.Invite i = Server.Invite.parse("c=ABCD-EFGH-JKLM&f=" + f + "&a=192.168.1.2%3A8444&a=mediator.local%3A8444");
        check("a scanned link is read", i.code.equals("ABCD-EFGH-JKLM") && i.fingerprint.equals(f)
                && i.addresses.equals(Arrays.asList("https://192.168.1.2:8444", "https://mediator.local:8444")));
        for (String bad : new String[]{null, "", "c=ABCD-EFGH-JKLM&a=host", "c=ABCD-EFGH-JKLM&f=" + f,
                "c=x&f=" + f + "&a=host", "c=ABCD-EFGH-JKLM&f=" + f + "&a=evil%40host", "c=%zz&f=" + f + "&a=host"}) {
            check("a bad link is refused: " + bad, failure(() -> Server.Invite.parse(bad)).startsWith("IllegalArgument"));
        }
    }

    /** Pairs from what the server's square code carries, with dead addresses first. */
    private static void scan(String address, String query) throws Exception {
        Server.Invite real = Server.Invite.parse(query);
        String zeros = String.join("", Collections.nCopies(64, "0"));
        Server.Invite other = Server.Invite.parse("c=" + real.code + "&f=" + zeros + "&a=" + address);
        String refused = failure(() -> Server.pair(other, "Scanned"));
        check("a different certificate gets nothing: " + refused, refused.contains("SSL"));
        Server.Invite invite = Server.Invite.parse(
                "c=" + real.code + "&f=" + real.fingerprint + "&a=127.0.0.1%3A1&a=" + address);
        Server.Pairing p = Server.pair(invite, "Scanned");
        check("paired by scanning at " + p.address, p.name.equals("Scanned") && p.address.equals(Server.baseOf(address))
                && p.fingerprint.equals(real.fingerprint));
        check("it learned other addresses: " + p.addresses, p.addresses.size() > 1 && p.addresses.get(0).equals(p.address));
        List<String> moved = Arrays.asList("https://127.0.0.1:1", p.address);
        check("a server that moved is found", Server.find(moved, p.fingerprint).equals(p.address));
        new Server(p.address, p.fingerprint, p.token).missing(Collections.singletonList(new Server.Item("a", 1, 0)));
    }

    private static void backup(String address, String code, Path folder) throws Exception {
        String wrong = failure(() -> Server.pair(address, "AAAA-AAAA-AAAA", "Test"));
        check("a wrong code is refused: " + wrong, wrong.startsWith("Refused"));
        Server.Pairing p = Server.pair(address, code.toLowerCase(), "Test Phone");
        check("paired as " + p.name + " for " + p.user, p.name.equals("Test Phone") && p.user.equals("demo")
                && p.fingerprint.length() == 64 && !p.token.isEmpty());
        Files.write(folder.resolve("pairing"), Arrays.asList(p.address, p.fingerprint, p.token));

        char[] zeros = new char[64];
        Arrays.fill(zeros, '0');
        Server impostor = new Server(p.address, new String(zeros), p.token);
        String refused = failure(() -> impostor.missing(Arrays.asList(new Server.Item("a", 1, 0))));
        check("another certificate is not trusted: " + refused, refused.contains("SSL"));

        Server server = new Server(p.address, p.fingerprint, p.token);
        byte[] video = new byte[20 * 1024 * 1024 + 123];
        new Random(7).nextBytes(video);
        Files.write(folder.resolve("video.bin"), video);
        Server.Item item = new Server.Item(Names.path("DCIM/Camera/", "clip \"1\" é.mp4"), video.length, 1_700_000_000_000L);
        Server.Item song = new Server.Item("Music/song.mp3", 3, 1_600_000_000_000L);
        check("both are missing at first", server.missing(Arrays.asList(item, song)).equals(Arrays.asList(0, 1)));

        long[] opened = {-1};
        Server.Source source = offset -> {
            opened[0] = offset;
            InputStream in = new ByteArrayInputStream(video);
            if (in.skip(offset) != offset) throw new IOException("skip");
            return in;
        };
        String stopped = failure(() -> server.upload(item, source, cancelAfter(10 << 20)));
        check("an upload can be stopped: " + stopped, stopped.startsWith("Cancelled"));
        server.upload(item, source, cancelAfter(Long.MAX_VALUE));
        check("it resumed at " + opened[0], opened[0] >= 8 << 20);
        server.upload(song, offset -> new ByteArrayInputStream("abc".getBytes()), cancelAfter(Long.MAX_VALUE));
        check("nothing is missing afterwards", server.missing(Arrays.asList(item, song)).isEmpty());
        String shortened = failure(() -> server.upload(new Server.Item("Music/cut.mp3", 100, 1),
                offset -> new ByteArrayInputStream(new byte[10]), cancelAfter(Long.MAX_VALUE)));
        check("a file that changed is reported: " + shortened, !shortened.isEmpty());
    }
}
