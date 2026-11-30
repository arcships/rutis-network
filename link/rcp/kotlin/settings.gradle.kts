pluginManagement {
    repositories { google(); gradlePluginPortal(); mavenCentral() }
    plugins { kotlin("android") version "2.2.21" }
}
dependencyResolutionManagement { repositories { mavenCentral(); google() } }
rootProject.name = "rutis-rcp"
if (providers.gradleProperty("android").orNull == "true") include(":android")

providers.gradleProperty("rutisSdk").orElse(providers.environmentVariable("RUTIS_SDK")).orNull?.let { sdk ->
    includeBuild(file(sdk).resolve("kotlin/rutis"))
    include(":host")
    if (providers.gradleProperty("android").orNull == "true") include(":android-host")
}
