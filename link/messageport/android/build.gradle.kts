plugins {
    id("com.android.library") version "8.11.1"
    kotlin("android") version "2.2.21"
    id("com.google.devtools.ksp") version "2.2.21-2.0.4"
}

android {
    namespace = "arcships.messageport"
    compileSdk = 34
    defaultConfig {
        minSdk = 29
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}
kotlin { jvmToolchain(17) }

dependencies {
    api("io.github.arcships:rutis:0.25.2")
    implementation("androidx.webkit:webkit:1.12.1")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
    add("kspAndroidTest", "io.github.arcships:rutis-ksp:0.25.2")
    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
}

// The browser and Android tests load the same page code and public ESM builds.
val stagePage by tasks.registering(Sync::class) {
    from("../../page/dist/page.mjs") { rename { "endpoint.mjs" } }
    from("../dist/port.js") { rename { "port.mjs" } }
    from("../test/browser/peer.mjs", "../test/browser/services.mjs")
    into(layout.buildDirectory.dir("page-assets"))
    doFirst {
        check(inputs.files.files.all { it.isFile }) { "Build link/page and link/messageport first" }
    }
}
android.sourceSets["androidTest"].assets.srcDir(layout.buildDirectory.dir("page-assets"))
tasks.matching { it.name == "mergeDebugAndroidTestAssets" }.configureEach { dependsOn(stagePage) }
