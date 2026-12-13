pluginManagement {
    repositories { google(); gradlePluginPortal(); mavenCentral() }
}
dependencyResolutionManagement { repositories { mavenCentral(); google() } }
rootProject.name = "rutis-messageport"
val sdk = providers.gradleProperty("rutisSdk").orElse(providers.environmentVariable("RUTIS_SDK"))
if (sdk.isPresent) includeBuild(file(sdk.get()).resolve("kotlin/rutis"))
