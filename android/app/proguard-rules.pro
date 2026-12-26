# Keep gomobile JNI bindings intact when R8 minification is enabled.
-keep class mobile.** { *; }
-keep class go.** { *; }

# Keep Tink / AndroidX Security Crypto classes used by EncryptedSharedPreferences.
-keep class com.google.crypto.tink.** { *; }
-keep class androidx.security.crypto.** { *; }
-dontwarn com.google.crypto.tink.**
-dontwarn org.conscrypt.**
-dontwarn org.openjsse.**
-dontwarn org.bouncycastle.**

# Keep Android JSON model handling and Room/SAF reflection safe.
-keepattributes *Annotation*,Signature,InnerClasses,EnclosingMethod
-keep class org.json.** { *; }
-keep class com.reelvault.app.data.** { *; }
