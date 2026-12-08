import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;

public class RecordCodec {
    private static final String DOMAIN_TAG = "PRISM-CODEC-V2";

    public static byte[] decode(byte[] payload, String stage1Key, String salt) throws Exception {
        MessageDigest sha256 = MessageDigest.getInstance("SHA-256");
        byte[] seed = (stage1Key + ":" + salt + ":" + DOMAIN_TAG).getBytes(StandardCharsets.UTF_8);
        byte[] block = sha256.digest(seed);

        byte[] out = new byte[payload.length];
        for (int i = 0; i < payload.length; i++) {
            int idx = i % block.length;
            if (i > 0 && idx == 0) {
                block = sha256.digest(block);
            }
            int k = block[idx] & 0xFF;
            int mask = (k ^ ((i * 19 + 7) & 0xFF)) & 0xFF;
            int unmasked = (payload[i] & 0xFF) ^ mask;
            int plain = ((unmasked >>> 3) | ((unmasked << 5) & 0xFF)) & 0xFF;
            out[i] = (byte) plain;
        }
        return out;
    }

    public static void main(String[] args) throws Exception {
        if (args.length != 3) {
            System.err.println("Usage: java RecordCodec <payload_file> <stage1_key> <salt_file>");
            System.exit(1);
        }
        byte[] payload = Files.readAllBytes(Path.of(args[0]));
        String stage1Key = args[1].trim();
        String salt = Files.readString(Path.of(args[2]), StandardCharsets.UTF_8).trim();
        byte[] decoded = decode(payload, stage1Key, salt);
        System.out.write(decoded);
        System.out.flush();
    }
}
